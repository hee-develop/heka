package claudecode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Entry 의 종류다.
const (
	EntryUser      = "user"      // 사용자가 친 글
	EntryAssistant = "assistant" // 에이전트의 응답
	EntryTool      = "tool"      // 도구 호출의 요약
)

const (
	toolInputRunes = 2000 // 도구 입력은 요약이라 이만큼만 남긴다
	toolErrorRunes = 300  // 실패한 도구 결과의 앞부분
)

// Entry 는 세션 기록에서 추린 한 토막이다.
type Entry struct {
	UUID string
	Time time.Time
	Kind string
	Text string
}

// Found 는 에이전트가 직접 찾아(heka_find, heka find) 받은 항목이다.
type Found struct {
	ID   string
	Time time.Time
}

// Record 는 세션 판정이 읽는, 추린 세션 기록이다.
type Record struct {
	Cwd     string
	Entries []Entry
	Found   []Found
}

// IsMainTranscript 는 경로가 그 세션의 Claude Code 본체 기록인가. 본체 기록의 파일 이름은 세션 id 다.
// 다른 도구의 연결부가 적은 기록과 서브에이전트 기록은 이름이 다르다.
func IsMainTranscript(path, session string) bool {
	return session != "" && filepath.Base(path) == session+".jsonl"
}

type recordLine struct {
	Type        string    `json:"type"`
	UUID        string    `json:"uuid"`
	Timestamp   time.Time `json:"timestamp"`
	Cwd         string    `json:"cwd"`
	IsSidechain bool      `json:"isSidechain"`
	Message     struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type recordPart struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

var (
	foundRe    = regexp.MustCompile(`(?m)^\[([a-z0-9][a-z0-9-]*)\] `) // 조회 결과의 항목 머리. 본문은 들여쓰므로 맞지 않는다
	hekaFindRe = regexp.MustCompile(`\bheka\s+find\b`)
)

// ReadRecord 는 세션 기록 파일에서 사용자가 친 글, 에이전트의 응답, 도구 호출의 요약, 조회로 받은 항목을 모은다.
// 사용자의 글은 UserTexts 와 같은 규칙으로 가린다. 사용자의 글과 응답은 줄이지 않고, 도구의 입력은 앞부분만 남기며,
// 도구 결과는 실패했을 때만 앞부분을 붙인다. 생각(thinking)과 서브에이전트의 줄은 뺀다.
// 깨진 줄은 건너뛰고, 파일을 못 열면 오류다.
func ReadRecord(path string, toolPrefixes []string) (*Record, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	type call struct {
		entry int
		find  bool
	}
	rec := &Record{}
	asks, seen, calls := map[string]bool{}, map[string]bool{}, map[string]call{}
	add := func(l recordLine, kind, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		// 작업 중에 보낸 메시지는 두 줄로 남을 수 있다. 바로 앞의 사용자 글과 같으면 한 번만 센다.
		if n := len(rec.Entries); kind == EntryUser && n > 0 && rec.Entries[n-1].Kind == EntryUser && rec.Entries[n-1].Text == text {
			return
		}
		rec.Entries = append(rec.Entries, Entry{UUID: l.UUID, Time: l.Timestamp, Kind: kind, Text: text})
	}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, rerr := r.ReadBytes('\n')
		var l recordLine
		if (mayHoldUserText(line) || bytes.Contains(line, []byte(`"assistant"`))) && json.Unmarshal(line, &l) == nil &&
			!l.IsSidechain && l.UUID != "" && !seen[l.UUID] && (l.Type == "user" || l.Type == "assistant" || l.Type == "attachment") {
			seen[l.UUID] = true
			if rec.Cwd == "" {
				rec.Cwd = l.Cwd
			}
			var texts []string
			for _, t := range lineTexts(line, asks) { // assistant 줄이면 질문 도구 호출을 기억해 둔다
				texts = append(texts, userFragments(t, toolPrefixes)...)
			}
			add(l, EntryUser, strings.Join(texts, "\n"))
			var parts []recordPart
			if l.Type != "attachment" && json.Unmarshal(l.Message.Content, &parts) != nil {
				parts = nil
			}
			for _, p := range parts {
				switch {
				case l.Type == "assistant" && p.Type == "text":
					add(l, EntryAssistant, p.Text)
				case l.Type == "assistant" && p.Type == "tool_use":
					add(l, EntryTool, p.Name+" "+headRunes(compactJSON(p.Input), toolInputRunes))
					calls[p.ID] = call{len(rec.Entries) - 1, isFind(p)}
				case l.Type == "user" && p.Type == "tool_result":
					c, ok := calls[p.ToolUseID]
					if !ok {
						continue
					}
					out := strings.Join(contentTexts(p.Content), "\n")
					if p.IsError {
						rec.Entries[c.entry].Text += "\n(실패) " + headRunes(out, toolErrorRunes)
						continue
					}
					if c.find {
						for _, m := range foundRe.FindAllStringSubmatch(out, -1) {
							rec.Found = append(rec.Found, Found{ID: m[1], Time: l.Timestamp})
						}
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return rec, nil
			}
			return nil, rerr
		}
	}
}

// isFind 는 heka 의 조회를 부른 도구 호출인가. MCP 도구와 셸의 `heka find` 를 본다.
func isFind(p recordPart) bool {
	if strings.HasSuffix(p.Name, "__heka_find") {
		return true
	}
	var in struct {
		Command string `json:"command"`
	}
	return p.Name == "Bash" && json.Unmarshal(p.Input, &in) == nil && hekaFindRe.MatchString(in.Command)
}

func compactJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(b.String())
}

// headRunes 는 앞 n 글자만 남기고 줄인 글자 수를 적는다.
func headRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return fmt.Sprintf("%s…(%d자 줄임)", string(r[:n]), len(r)-n)
}

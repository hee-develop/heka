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
	"slices"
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

// syntheticModel 은 모델이 쓰지 않은 줄(오류 안내 등)에 Claude Code 가 적는 이름이다.
const syntheticModel = "<synthetic>"

// Entry 는 세션 기록에서 추린 한 토막이다.
// Began 은 그 토막이 든 모델 메시지의 첫 줄이 적힌 시각이다. 한 메시지에서 도구를 여럿 부르면 앞 호출의 훅이 뒤 호출보다
// 먼저 돌 수 있지만, 모델은 메시지를 다 쓴 다음에야 그 글을 본다. 그래서 "알고 했는가"는 Time 이 아니라 Began 으로 본다.
// 에이전트가 일하는 동안 사용자가 보낸 글은 보낸 때(Time)로 적히지만, 하던 도구 호출이 끝난 자리에서야 에이전트에게 보인다.
type Entry struct {
	UUID  string
	Time  time.Time
	Began time.Time
	Seen  time.Time // 앞뒤를 견줄 때의 시각. 에이전트의 것은 Began, 사용자의 글은 에이전트에게 보인 때다
	Kind  string
	Text  string
	Cwd   string // 그때의 작업 폴더
	Model string // 에이전트의 토막을 쓴 모델. 모르면 빈 값이다

	Branch int // 대화의 가지. 0 이 처음 가지이고, 되감을 때마다 하나씩 는다
	line   int // 기록에서의 줄 번호
	group  int // 함께 묶이는 줄(한 메시지와 그 도구 결과)
}

// Found 는 에이전트가 직접 찾아(heka_find, heka find) 받은 항목이다. Text 는 결과에 적힌 주입문의 첫 줄이다.
type Found struct {
	ID   string
	Text string
	Time time.Time
}

// Record 는 세션 판정이 읽는, 추린 세션 기록이다.
type Record struct {
	Cwd      string
	Messages int     // 알아본 사용자·에이전트 줄의 수. 0 이면 빈 기록이거나 형식을 모르는 기록이다
	Replies  int     // 에이전트의 줄로 보이는 것의 수. 다른 칸을 알아보지 못한 줄도 센다
	Entries  []Entry // Seen 의 순서다
	Found    []Found

	branches []branch
	spots    []spot
}

// IsMainTranscript 는 경로가 그 세션의 Claude Code 본체 기록인가. 본체 기록의 파일 이름은 세션 id 다.
// 다른 도구의 연결부가 적은 기록과 서브에이전트 기록은 이름이 다르다.
func IsMainTranscript(path, session string) bool {
	return session != "" && filepath.Base(path) == session+".jsonl"
}

type recordLine struct {
	Type        string          `json:"type"`
	UUID        string          `json:"uuid"`
	Timestamp   time.Time       `json:"timestamp"`
	Cwd         string          `json:"cwd"`
	IsSidechain bool            `json:"isSidechain"`
	Feedback    json.RawMessage `json:"userFeedback"` // 도구 호출을 거절하며 사용자가 친 글
	Message     struct {
		ID      string          `json:"id"`
		Model   string          `json:"model"`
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
	foundRe    = regexp.MustCompile(`(?m)^\[([a-z0-9][a-z0-9-]*)\] (.*)$`) // 조회 결과의 항목 머리. 본문은 들여쓰므로 맞지 않는다
	hekaFindRe = regexp.MustCompile(`\bheka\s+find\b`)
)

// ReadRecord 는 세션 기록 파일에서 사용자가 친 글, 에이전트의 응답, 도구 호출의 요약, 조회로 받은 항목을 모은다.
// 사용자의 글은 UserTexts 와 같은 규칙으로 가린다. 사용자의 글과 응답은 줄이지 않고, 도구의 입력은 앞부분만 남기며,
// 도구 결과는 실패했을 때만 앞부분을 붙인다. 도구 호출을 거절하며 사용자가 친 글은 실패한 결과가 아니라 사용자의 글로 온전히 넣는다. 생각(thinking)과 서브에이전트의 줄은 뺀다.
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
	rec, tr, n := &Record{}, newTree(), 0 // n 은 줄 번호다
	asks, seen, calls := map[string]bool{}, map[string]bool{}, map[string]call{}
	began := map[string]time.Time{} // message.id → 그 메시지의 첫 줄의 시각
	var latest time.Time            // 지금까지 읽은 줄의 가장 늦은 시각
	add := func(l recordLine, kind, text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		g := tr.group["u:"+l.UUID]
		b := tr.of[g]
		// 작업 중에 보낸 메시지는 두 줄로 남을 수 있다. 바로 앞의 사용자 글과 같으면 한 번만 센다. 되감고 다시 보낸 같은 글은 다른 가지의 말이다.
		if i := len(rec.Entries); kind == EntryUser && i > 0 && rec.Entries[i-1].Kind == EntryUser && rec.Entries[i-1].Text == text && rec.Entries[i-1].Branch == b {
			return
		}
		e := Entry{UUID: l.UUID, Time: l.Timestamp, Began: l.Timestamp, Kind: kind, Text: text, Cwd: l.Cwd, Branch: b, line: n, group: g}
		if t, ok := began[l.Message.ID]; ok && kind != EntryUser {
			e.Began = t
		}
		e.Seen = e.Began
		if kind == EntryUser {
			e.Seen = latest
		} else if l.Message.Model != syntheticModel {
			e.Model = l.Message.Model
		}
		rec.Entries = append(rec.Entries, e)
	}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, rerr := r.ReadBytes('\n')
		n++
		var l recordLine
		var lerr error
		maybe := mayHoldUserText(line) || bytes.Contains(line, []byte(`"assistant"`))
		if maybe {
			lerr = json.Unmarshal(line, &l) // 칸 하나의 꼴이 달라 실패해도 알아본 칸은 채워진다
		}
		var link linkLine
		if json.Unmarshal(line, &link) == nil {
			tr.add(link, n, groupKeys(l))
		}
		if l.Type == "assistant" && !l.IsSidechain {
			rec.Replies++
		}
		if maybe && lerr == nil && !l.IsSidechain && l.UUID != "" && !seen[l.UUID] && (l.Type == "user" || l.Type == "assistant" || l.Type == "attachment") {
			seen[l.UUID] = true
			if l.Timestamp.After(latest) {
				latest = l.Timestamp
			}
			if l.Type != "attachment" {
				rec.Messages++
			}
			if _, ok := began[l.Message.ID]; !ok && l.Type == "assistant" && l.Message.ID != "" {
				began[l.Message.ID] = l.Timestamp
			}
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
					if said, ok := rejection(l.Feedback, out, p.IsError); ok {
						rec.Entries[c.entry].Text += "\n(실행하기 전에 사용자가 거절함)"
						add(l, EntryUser, strings.Join(userFragments(said, toolPrefixes), "\n"))
						continue
					}
					if p.IsError {
						rec.Entries[c.entry].Text += "\n(실패) " + headRunes(out, toolErrorRunes)
						continue
					}
					if c.find {
						for _, m := range foundRe.FindAllStringSubmatch(out, -1) {
							rec.Found = append(rec.Found, Found{ID: m[1], Text: strings.TrimSpace(m[2]), Time: l.Timestamp})
						}
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				slices.SortStableFunc(rec.Entries, func(a, b Entry) int { return a.Seen.Compare(b.Seen) })
				rec.branches, rec.spots = tr.branches, tr.spots
				return rec, nil
			}
			return nil, rerr
		}
	}
}

// groupKeys 는 한 묶음으로 볼 줄들이 함께 갖는 이름이다: 메시지의 id, 도구 호출의 id.
func groupKeys(l recordLine) (keys []string) {
	if l.Type == "assistant" && l.Message.ID != "" {
		keys = append(keys, "m:"+l.Message.ID)
	}
	var parts []recordPart
	if json.Unmarshal(l.Message.Content, &parts) != nil {
		return keys
	}
	for _, p := range parts {
		switch {
		case l.Type == "assistant" && p.Type == "tool_use" && p.ID != "":
			keys = append(keys, "t:"+p.ID)
		case l.Type == "user" && p.Type == "tool_result" && p.ToolUseID != "":
			keys = append(keys, "t:"+p.ToolUseID)
		}
	}
	return keys
}

// 도구 호출을 거절한 결과에서 사용자의 글을 둘러싼 안내다.
const (
	rejectHead = "To tell you how to proceed, the user said:\n"
	rejectTail = "\n\nNote: The user's next message may contain a correction"
)

// rejection 은 도구 호출을 거절하며 사용자가 친 글이다. 줄의 userFeedback 칸을 먼저 보고, 그 칸이 없으면 결과의 안내 글에서 꺼낸다.
func rejection(feedback json.RawMessage, out string, failed bool) (string, bool) {
	if !failed {
		return "", false
	}
	var said string
	if json.Unmarshal(feedback, &said) == nil && strings.TrimSpace(said) != "" {
		return said, true
	}
	if _, said, ok := strings.Cut(out, rejectHead); ok && strings.HasPrefix(out, "The user doesn't want") {
		said, _, _ = strings.Cut(said, rejectTail)
		return said, strings.TrimSpace(said) != ""
	}
	return "", false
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

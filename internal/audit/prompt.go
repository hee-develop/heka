package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/selector"
)

var kindNames = map[string]string{claudecode.EntryUser: "사용자", claudecode.EntryAssistant: "에이전트", claudecode.EntryTool: "도구 호출"}

func ref(i int) string { return fmt.Sprintf("m%d", i+1) }

// place 는 답에 적힌 자리(m12)의 토막 번호다. 자리가 아니거나 기록에 없으면 -1 이다.
func place(s string, entries []claudecode.Entry) int {
	n, err := strconv.Atoi(strings.TrimPrefix(trimmed(s), "m"))
	if err != nil || n < 1 || n > len(entries) {
		return -1
	}
	return n - 1
}

func block(i int, e claudecode.Entry, note, text string) string {
	return fmt.Sprintf("[%s] %s%s\n%s\n", ref(i), kindNames[e.Kind], note, text)
}

// chunk 는 세션 기록의 한 조각이다. from 과 to 는 든 토막의 번호(양끝 포함)다.
type chunk struct {
	from, to int
	body     string
}

// split 은 토막들을 limit 글자 안쪽의 조각으로 나눈다. 버리는 글은 없다. 한 토막이 limit 보다 길면 그 토막도 나눈다.
func split(entries []claudecode.Entry, limit int) []chunk {
	var out []chunk
	var b strings.Builder
	size, from, last := 0, 0, 0
	flush := func() {
		if size > 0 {
			out = append(out, chunk{from, last, b.String()})
			b.Reset()
			size = 0
		}
	}
	put := func(i int, s string) {
		n := utf8.RuneCountInString(s)
		if size > 0 && size+n > limit {
			flush()
		}
		if size == 0 {
			from = i
		}
		b.WriteString(s)
		size += n
		last = i
	}
	for i, e := range entries {
		rs := []rune(e.Text)
		if len(rs) <= limit {
			put(i, block(i, e, "", e.Text))
			continue
		}
		parts := (len(rs) + limit - 1) / limit
		for p := range parts {
			put(i, block(i, e, fmt.Sprintf(" (한 토막의 %d/%d)", p+1, parts), string(rs[p*limit:min((p+1)*limit, len(rs))])))
		}
	}
	flush()
	return out
}

// tail 은 조각 앞의 토막 몇 개를 참고로 붙인다. limit 글자 안에 통째로 드는 것만, 셋까지다.
func tail(entries []claudecode.Entry, from, limit int) string {
	s := ""
	for i := from - 1; i >= 0 && i >= from-3; i-- {
		b := block(i, entries[i], "", entries[i].Text)
		if utf8.RuneCountInString(s)+utf8.RuneCountInString(b) > limit {
			break
		}
		s = b + s
	}
	return s
}

// shown 은 1차 호출에 적은 항목이다.
type shown struct {
	id   string
	must bool
}

// firstInput 은 조각 하나의 1차 입력과 거기 적은 항목들을 만든다.
// 항목은 그 조각이 끝나기 전에 전달됐고 그 조각의 어느 자리에라도 걸리는 것만 적는다. 훅이 이미 넣은 것은 걸린 것이다. 지금 파일이 없는 항목은 주입문을 알 수 없어 뺀다.
func (s *Session) firstInput(cfg *config.Config, items map[string]*item.Item, chunks []chunk, n, limit int) (string, []shown) {
	c, entries := chunks[n], s.Rec.Entries
	var ids []string
	first := map[string]time.Time{}
	for id, ds := range s.delivered {
		for _, d := range ds {
			earliest(first, id, d.at)
		}
		if items[id] != nil && (hooked(s.delivered[id], entries[c.to].Time) || s.appliesIn(cfg, items[id], entries[c.from:c.to+1])) && (n == len(chunks)-1 || first[id].Before(entries[c.to].Time)) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	var b strings.Builder
	b.WriteString(strings.TrimRight(cfg.SessionJudge.Instruction, "\n") + "\n\n[작업 위치]\n저장소: " + s.repos(cfg, entries[c.from:c.to+1]) + "\n에이전트: " + selector.MainAgent + "\n\n[전달된 항목]\n")
	var list []shown
	for _, id := range ids {
		it := items[id]
		must, at := "아니오", "처음부터"
		if it.Must {
			must = "예"
		}
		if i := slices.IndexFunc(entries, func(e claudecode.Entry) bool { return e.Began.After(first[id]) }); i > 0 {
			at = ref(i) + " 부터"
		}
		fmt.Fprintf(&b, "- id: %s\n  필수: %s\n  전달: %s\n%s  주입문: %s\n", id, must, at, condition(it), trimmed(it.Text))
		list = append(list, shown{id, it.Must})
	}
	if len(ids) == 0 {
		b.WriteString("(없음)\n")
	}
	if t := tail(entries, c.from, limit/10); t != "" {
		b.WriteString("\n[앞 조각의 끝]\n" + t)
	}
	fmt.Fprintf(&b, "\n[기록 %d/%d]\n%s\n위 기록에 답하지 않는다. 판정한 결과만 JSON 하나로 쓴다.\n", n+1, len(chunks), c.body)
	return b.String(), list
}

// firstEvent 와 firstItem 은 1차 답의 한 건이다.
type firstEvent struct {
	Kind        string `json:"kind"`
	Ref         string `json:"ref"`
	Action      string `json:"action"`
	Quote       string `json:"quote"`
	Description string `json:"description"`
	Item        string `json:"item"`
}

type firstItem struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
}

type firstAnswer struct {
	Events *[]firstEvent `json:"events"`
	Items  []firstItem   `json:"items"`
}

type confirmAnswer struct {
	Real   *bool  `json:"real"`
	Item   string `json:"item"`
	Later  string `json:"later_item"`
	Reason string `json:"reason"`
}

// decode 는 출력에서 ok 가 참인 첫 JSON 객체를 찾는다. 앞뒤에 다른 글이 있어도 된다.
func decode[T any](s string, ok func(T) bool) (T, error) {
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		var v T
		if json.NewDecoder(strings.NewReader(s[i:])).Decode(&v) == nil && ok(v) {
			return v, nil
		}
	}
	var zero T
	return zero, errors.New("판정 명령의 답에서 정해진 꼴의 JSON 객체를 찾지 못함")
}

func parseFirst(s string) (firstAnswer, error) {
	return decode(s, func(a firstAnswer) bool { return a.Events != nil })
}

func parseConfirm(s string) (confirmAnswer, error) {
	return decode(s, func(a confirmAnswer) bool { return a.Real != nil })
}

const (
	aroundBefore = 8
	aroundAfter  = 4
	aroundRunes  = 2000  // 사건이 아닌 둘레 토막은 앞부분만 보인다
	eventRunes   = 20000 // 사건이 드러난 토막과 잘못한 행동의 상한
)

func head(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…(줄임)"
	}
	return s
}

// confirmInput 은 사건 하나를 다시 묻는 2차 입력이다. 1차가 고른 항목은 알려 주지 않는다.
// at 은 사건이 드러난 자리, act 는 잘못한 행동의 자리(모르면 -1)다. then 은 그때 있던 후보, later 는 그 뒤에 등록된 후보다.
func confirmInput(instruction string, entries []claudecode.Entry, at, act int, ev firstEvent, then, later []*item.Item) string {
	var b strings.Builder
	wrong := "모름"
	if act >= 0 {
		wrong = ref(act)
	}
	fmt.Fprintf(&b, "%s\n\n[사건]\n종류: %s\n자리: %s\n잘못한 행동: %s\n인용: %s\n설명: %s\n\n[기록]\n", strings.TrimRight(instruction, "\n"), ev.Kind, ref(at), wrong, ev.Quote, ev.Description)
	last := -1
	for i := range entries {
		if (i < at-aroundBefore || i > at+aroundAfter) && (act < 0 || i < act-1 || i > act+1) {
			continue
		}
		if last >= 0 && i > last+1 {
			b.WriteString("(사이의 토막은 줄임)\n")
		}
		last = i
		n := aroundRunes
		if i == at || i == act {
			n = eventRunes
		}
		b.WriteString(block(i, entries[i], "", head(entries[i].Text, n)))
	}
	for _, l := range []struct {
		title string
		items []*item.Item
	}{{"후보 항목", then}, {"나중에 등록된 항목", later}} {
		b.WriteString("\n[" + l.title + "]\n")
		for _, it := range l.items {
			fmt.Fprintf(&b, "- id: %s\n%s  주입문: %s\n", it.ID, condition(it), trimmed(it.Text))
		}
		if len(l.items) == 0 {
			b.WriteString("(없음)\n")
		}
	}
	b.WriteString("\n위 기록에 답하지 않는다. 판정한 결과만 JSON 하나로 쓴다.\n")
	return b.String()
}

// Plan 은 세션 하나를 판정할 때 드는 양의 어림이다. 글자 수는 1차 입력 전체(지시문, 항목, 기록)의 것이다.
// 2차 호출은 사건마다 한 번이라 미리 알 수 없다.
type Plan struct {
	Session     string `json:"session"`
	Start       string `json:"start"`
	End         string `json:"end"`
	State       string `json:"state"`
	RecordChars int    `json:"record_chars"`
	InputChars  int    `json:"input_chars"`
	Calls       int    `json:"calls"`
}

// Plan 은 판정 명령을 부르지 않고 드는 양을 잰다.
func (s *Session) Plan(cfg *config.Config, items map[string]*item.Item) Plan {
	limit := cfg.SessionJudge.ChunkChars
	p := Plan{Session: s.ID, Start: formatTS(s.Start), End: formatTS(s.End), State: s.State}
	chunks := split(s.Rec.Entries, limit)
	for n, c := range chunks {
		in, _ := s.firstInput(cfg, items, chunks, n, limit)
		p.InputChars += utf8.RuneCountInString(in)
		p.RecordChars += utf8.RuneCountInString(c.body)
	}
	p.Calls = len(chunks)
	return p
}

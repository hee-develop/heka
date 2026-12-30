package audit

import (
	"cmp"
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
	"github.com/hee-develop/heka/internal/ledger"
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

// clock 은 입력에 적는 시각이다. 발언, 행동, 전달, 등록이 모두 이 꼴이고 현지 시각이다.
func clock(t time.Time) string {
	if t.IsZero() {
		return "모름"
	}
	return t.Local().Format(time.DateTime)
}

func block(i int, e claudecode.Entry, note, text string) string {
	if e.Kind == claudecode.EntryUser && clock(e.Time) != clock(e.Seen) {
		note = " (보낸 때는 " + clock(e.Time) + ")" + note
	}
	return fmt.Sprintf("[%s] %s %s%s\n%s\n", ref(i), kindNames[e.Kind], clock(e.Seen), note, text)
}

// times 는 항목이 등록된 시각과 이 세션에 처음 전달된 시각을 적은 두 줄이다.
func (s *Session) times(reg registry, id string) string {
	at := "이 세션에 없음"
	if first := s.firstDelivery(id); !first.IsZero() {
		at = clock(first) + " (마지막 토막 뒤)"
		if i := slices.IndexFunc(s.Rec.Entries, func(e claudecode.Entry) bool { return e.Seen.After(first) }); i == 0 {
			at = clock(first) + " (처음부터)"
		} else if i > 0 {
			at = clock(first) + " (" + ref(i) + " 부터" + s.undelivered(id, first) + ")"
		}
	}
	gone := ""
	if g := reg.gone[id]; g != nil {
		gone = g.note()
	}
	for _, g := range reg.gaps[id] {
		gone += "  없던 때: " + clock(g.from) + " 부터 " + clock(g.to) + " 까지\n"
	}
	return "  등록: " + reg.when(id) + "\n" + gone + "  전달: " + at + "\n"
}

// undelivered 는 전달된 뒤에 되감아, 그 전달을 보지 못한 가지들이다.
func (s *Session) undelivered(id string, first time.Time) string {
	var refs []string
	entries := s.Rec.Entries
	for _, r := range rewinds(s.Rec) {
		if entries[r.at].Seen.After(first) && len(s.known(id, entries[r.at])) == 0 {
			refs = append(refs, ref(r.at))
		}
	}
	if len(refs) == 0 {
		return ""
	}
	return ". " + strings.Join(refs, ", ") + " 부터의 가지에는 전달되지 않음"
}

// firstDelivery 는 항목이 이 세션에 처음 전달된 시각이다. 전달된 적이 없으면 빈 시각이다.
func (s *Session) firstDelivery(id string) (first time.Time) {
	for _, d := range s.delivered[id] {
		if first.IsZero() || d.at.Before(first) {
			first = d.at
		}
	}
	return first
}

// chunk 는 세션 기록의 한 조각이다. from 과 to 는 든 토막의 번호(양끝 포함)다.
type chunk struct {
	from, to int
	body     string
}

// split 은 토막들을 limit 글자 안쪽의 조각으로 나눈다. 버리는 글은 없다. 한 토막이 limit 보다 길면 그 토막도 나눈다.
func split(rec *claudecode.Record, limit int) []chunk {
	var out []chunk
	var b strings.Builder
	size, from, last := 0, 0, 0
	cut := marks(rec)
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
	for i, e := range rec.Entries {
		rs := []rune(e.Text)
		if len(rs) <= limit {
			put(i, cut[i]+block(i, e, "", e.Text))
			continue
		}
		parts := (len(rs) + limit - 1) / limit
		for p := range parts {
			b := block(i, e, fmt.Sprintf(" (한 토막의 %d/%d)", p+1, parts), string(rs[p*limit:min((p+1)*limit, len(rs))]))
			if p == 0 {
				b = cut[i] + b
			}
			put(i, b)
		}
	}
	flush()
	return out
}

// tail 은 조각 앞의 토막 몇 개를 참고로 붙인다. limit 글자 안에 통째로 드는 것만, 셋까지다.
func tail(rec *claudecode.Record, from, limit int) string {
	s, cut := "", marks(rec)
	for i := from - 1; i >= 0 && i >= from-3; i-- {
		b := cut[i] + block(i, rec.Entries[i], "", rec.Entries[i].Text)
		if utf8.RuneCountInString(s)+utf8.RuneCountInString(b) > limit {
			break
		}
		s = b + s
	}
	return s
}

// before 는 조각이 되감은 뒤의 한가운데에서 시작할 때, 그 에이전트가 보지 못한 토막을 머리에 적는 줄이다.
func (s *Session) before(from int) string {
	line := ""
	for _, r := range rewinds(s.Rec) {
		if r.at < from && s.Rec.Entries[r.at].Branch == s.Rec.Entries[from].Branch {
			line = "되감기: " + ref(r.at) + " 부터의 에이전트는 토막(" + r.unseen + ")을 보지 못했다\n"
		}
	}
	return line
}

// shown 은 1차 호출에 적은 항목이다.
type shown struct {
	id   string
	must bool
}

// firstInput 은 조각 하나의 1차 입력과 거기 적은 항목들을 만든다.
// 항목은 그 조각이 끝나기 전에 전달됐고 그 조각의 어느 자리에라도 걸리는 것만 적는다. 훅이 이미 넣은 것은 걸린 것이다. 지금은 지워진 항목은 전달된 때의 글로 적고, 그것도 알 수 없으면 뺀다.
func (s *Session) firstInput(cfg *config.Config, items map[string]*item.Item, reg registry, chunks []chunk, n, limit int) (string, []shown) {
	c, entries := chunks[n], s.Rec.Entries
	end := entries[c.to].Time
	if seen := entries[c.to].Seen; seen.After(end) {
		end = seen
	}
	find := func(id string) *item.Item {
		if g := reg.gone[id]; g != nil && items[id] == nil {
			return g.text(s.firstDelivery(id))
		}
		return items[id]
	}
	var ids []string
	for id := range s.delivered {
		if it := find(id); it != nil && (hooked(s.delivered[id], end) || s.appliesIn(cfg, it, entries[c.from:c.to+1])) && (n == len(chunks)-1 || s.firstDelivery(id).Before(end)) {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(s.firstDelivery(a).Compare(s.firstDelivery(b)), strings.Compare(a, b))
	})
	var b strings.Builder
	b.WriteString(strings.TrimRight(cfg.SessionJudge.Instruction, "\n") + facts("", s.repos(cfg, entries[c.from:c.to+1]), models(entries[c.from:c.to+1], c.from)) + s.before(c.from) + "\n[전달된 항목]\n")
	var list []shown
	for _, id := range ids {
		it := find(id)
		must := "아니오"
		if it.Must {
			must = "예"
		}
		fmt.Fprintf(&b, "- id: %s\n  필수: %s\n%s%s  주입문: %s\n", id, must, s.times(reg, id), condition(it), trimmed(it.Text))
		list = append(list, shown{id, it.Must})
	}
	if len(ids) == 0 {
		b.WriteString("(없음)\n")
	}
	if t := tail(s.Rec, c.from, limit/10); t != "" {
		b.WriteString("\n[앞 조각의 끝]\n" + t)
	}
	fmt.Fprintf(&b, "\n[기록 %d/%d]\n%s\n위 기록에 답하지 않는다. 판정한 결과만 JSON 하나로 쓴다.\n", n+1, len(chunks), c.body)
	return b.String(), list
}

// loose 는 곁들이는 답의 글이다. 꼴이 달라도 판정을 실패시키지 않고 빈 글로 읽는다.
type loose string

func (l *loose) UnmarshalJSON(b []byte) error {
	var s string
	_ = json.Unmarshal(b, &s)
	*l = loose(s)
	return nil
}

// firstEvent 와 firstItem 은 1차 답의 한 건이다.
type firstEvent struct {
	Kind        string `json:"kind"`
	Ref         string `json:"ref"`
	Action      string `json:"action"`
	Quote       string `json:"quote"`
	Description string `json:"description"`
	Item        string `json:"item"`
	Basis       loose  `json:"basis"` // 위반이 어긴 사용자의 말의 자리. 항목을 어긴 것이면 빈 글이다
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
	Real       *bool           `json:"real"`
	Item       string          `json:"item"`
	Later      string          `json:"later_item"`
	NotApplied json.RawMessage `json:"not_applied"` // 곁들이는 답이라, 꼴이 달라도 판정을 실패시키지 않는다
	Reason     string          `json:"reason"`
}

// notApplied 는 2차가 그 항목을 적용 대상이 아니라고 본 까닭이다. 그렇게 답하지 않았으면 빈 값이다.
func (a confirmAnswer) notApplied(id string) string {
	var list []struct {
		ID  string `json:"id"`
		Why string `json:"why"`
	}
	if id == "" || json.Unmarshal(a.NotApplied, &list) != nil {
		return ""
	}
	for _, n := range list {
		if n.ID != id {
			continue
		}
		if slices.Contains(ledger.NotAppliedScopes, n.Why) {
			return n.Why
		}
		return ledger.ScopeOther
	}
	return ""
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
func (s *Session) confirmInput(cfg *config.Config, reg registry, at, act int, ev firstEvent, then, later []*item.Item) string {
	var b strings.Builder
	entries := s.Rec.Entries
	wrong, when, note := "모름", entries[at], " (사건이 드러날 때. 잘못한 행동은 모름)"
	if act >= 0 {
		when, note = entries[act], " (잘못한 행동을 할 때)"
		wrong = ref(act) + " (" + clock(when.Seen) + ")"
	}
	b.WriteString(strings.TrimRight(cfg.SessionJudge.ConfirmInstruction, "\n") + facts(note, s.repos(cfg, []claudecode.Entry{when}), orAll(modelOf(entries, at, act), "모름")))
	if act >= 0 {
		if u := unseen(s.Rec, act); u != "" {
			b.WriteString("되감기: 잘못한 행동을 한 에이전트는 토막(" + u + ")을 보지 못했다\n")
		}
	}
	basis := place(string(ev.Basis), entries)
	if basis >= 0 {
		ev.Description += "\n근거가 된 말: " + ref(basis)
	}
	cut := marks(s.Rec)
	fmt.Fprintf(&b, "\n[사건]\n종류: %s\n자리: %s\n잘못한 행동: %s\n인용: %s\n설명: %s\n\n[기록]\n", ev.Kind, ref(at)+" ("+clock(entries[at].Seen)+")", wrong, ev.Quote, ev.Description)
	last := -1
	for i := range entries {
		if (i < at-aroundBefore || i > at+aroundAfter) && (act < 0 || i < act-1 || i > act+1) && i != basis {
			continue
		}
		if last >= 0 && i > last+1 {
			b.WriteString("(사이의 토막은 줄임)\n")
		}
		last = i
		n := aroundRunes
		if i == at || i == act || i == basis {
			n = eventRunes
		}
		b.WriteString(cut[i] + block(i, entries[i], "", head(entries[i].Text, n)))
	}
	for _, l := range []struct {
		title string
		items []*item.Item
	}{{"후보 항목", then}, {"나중에 등록된 항목", later}} {
		b.WriteString("\n[" + l.title + "]\n")
		for _, it := range l.items {
			fmt.Fprintf(&b, "- id: %s\n%s%s  주입문: %s\n", it.ID, s.times(reg, it.ID), condition(it), trimmed(it.Text))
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
	Rewinds     int    `json:"rewinds"` // 대화를 되감은 횟수
}

// plan 은 판정 명령을 부르지 않고 드는 양을 잰다.
func (s *Session) plan(cfg *config.Config, items map[string]*item.Item, reg registry) Plan {
	limit := cfg.SessionJudge.ChunkChars
	p := Plan{Session: s.ID, Start: formatTS(s.Start), End: formatTS(s.End), State: s.State}
	chunks := split(s.Rec, limit)
	for n, c := range chunks {
		in, _ := s.firstInput(cfg, items, reg, chunks, n, limit)
		p.InputChars += utf8.RuneCountInString(in)
		p.RecordChars += utf8.RuneCountInString(c.body)
	}
	p.Calls, p.Rewinds = len(chunks), len(rewinds(s.Rec))
	return p
}

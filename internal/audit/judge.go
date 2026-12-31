package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hee-develop/heka/internal/action"
	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/index"
	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/judge"
	"github.com/hee-develop/heka/internal/ledger"
	"github.com/hee-develop/heka/internal/lookup"
	"github.com/hee-develop/heka/internal/session"
)

// LoadItems 는 지금 있는 항목을 id 로 모은다.
func LoadItems(home string, cfg *config.Config) (map[string]*item.Item, error) {
	list, err := item.LoadDir(filepath.Join(home, "items"), action.Vocab(cfg))
	if err != nil {
		return nil, err
	}
	m := map[string]*item.Item{}
	for _, it := range list {
		if it.Valid() {
			m[it.ID] = it
		}
	}
	return m, nil
}

// Judge 는 세션을 판정하는 데 쓰는 것이다.
type Judge struct {
	home  string
	cfg   *config.Config
	items map[string]*item.Item
	reg   registry
	ix    *index.Index
	old   *removedIndex // 지워진 항목의 색인. 없으면 nil
}

// Missing 은 후보에서 빠진 지워진 항목을 알리는 글이다. 없으면 빈 글이다.
func (j *Judge) Missing() string { return j.reg.missing() }

func (r registry) missing() string {
	switch {
	case r.err != nil:
		return "데이터 폴더의 git 이력을 읽지 못해 지워진 항목은 후보에서 빠집니다. 옛 세션의 \"미등록\"이 늘 수 있습니다: " + r.err.Error()
	case r.lost > 0:
		return fmt.Sprintf("지워진 항목 %d개는 옛 글을 찾지 못해 후보에서 빠집니다.", r.lost)
	}
	return ""
}

// Plans 는 세션마다 판정에 드는 양의 어림이다. 판정 명령을 부르지 않는다. missing 은 Judge.Missing 과 같다.
func Plans(home string, cfg *config.Config, rows []ledger.Row, sessions []*Session) (plans []Plan, missing string, err error) {
	items, err := LoadItems(home, cfg)
	if err != nil {
		return nil, "", err
	}
	reg, out := newRegistry(home, rows), []Plan{}
	for _, s := range sessions {
		out = append(out, s.plan(cfg, items, reg))
	}
	return out, reg.missing(), nil
}

// NewJudge 는 색인을 준비한다. 색인이 낡았으면 다시 만든다.
func NewJudge(home string, cfg *config.Config, rows []ledger.Row) (*Judge, error) {
	items, err := LoadItems(home, cfg)
	if err != nil {
		return nil, err
	}
	if err := index.Ensure(home, cfg); err != nil {
		return nil, err
	}
	ix, err := index.Open(home)
	if err != nil {
		return nil, err
	}
	reg := newRegistry(home, rows)
	old, err := newRemovedIndex(cfg, reg.gone)
	if err != nil {
		ix.Close()
		return nil, err
	}
	return &Judge{home, cfg, items, reg, ix, old}, nil
}

func (j *Judge) Close() {
	j.ix.Close()
	j.old.close()
}

// EvidenceEvent 는 사람이 확인할 사건의 근거다. 원장에 없는 인용과 설명이 여기에만 있다.
type EvidenceEvent struct {
	ledger.JudgedEvent
	Quote       string   `json:"quote"`
	QuoteFound  bool     `json:"quote_found"` // 인용이 그 토막에 글자 그대로 있는가
	Description string   `json:"description"`
	FirstItem   string   `json:"first_item"`
	Real        *bool    `json:"real,omitempty"`
	SecondItem  string   `json:"second_item"`
	SecondLater string   `json:"second_later_item,omitempty"` // 2차가 고른, 그 행동 뒤에 등록된 항목
	Reason      string   `json:"reason"`
	Also        []string `json:"also,omitempty"` // 같은 행동과 항목이라 이 사건에 합친 다른 답의 설명
}

// Evidence 는 세션 하나의 근거 파일이다.
type Evidence struct {
	Session    string              `json:"session"`
	Version    int                 `json:"version"`
	Transcript string              `json:"transcript"`
	Failure    string              `json:"failure,omitempty"`
	Events     []EvidenceEvent     `json:"events"`
	Items      []ledger.JudgedItem `json:"items"`
}

// EvidencePath 는 근거 파일의 경로다. 판마다 따로 두고, 실패는 failed 하나에 덮어쓴다.
func EvidencePath(home, id, version string) string {
	name := strings.TrimSuffix(filepath.Base(session.Path(home, id)), ".json")
	return filepath.Join(home, "audits", "evidence", name+"."+version+".json")
}

// Run 은 세션 하나를 판정해 근거 파일과 원장에 쓴다. 판정에 실패하면 실패한 줄을 남기고 까닭을 돌려준다.
func (j *Judge) Run(ctx context.Context, s *Session, now time.Time) error {
	sj := &ledger.SessionJudge{Session: s.ID, Version: j.cfg.SessionJudge.Version, Start: formatTS(s.Start), End: formatTS(s.End),
		NoHistory: j.reg.err != nil, Lost: j.reg.lost, Models: modelNames(s.Rec.Entries), Events: []ledger.JudgedEvent{}, Items: []ledger.JudgedItem{}}
	ev := &Evidence{Session: s.ID, Version: sj.Version, Transcript: s.Path, Events: []EvidenceEvent{}, Items: sj.Items}
	start := time.Now()
	for _, e := range s.Rec.Entries {
		sj.Chars += utf8.RuneCountInString(e.Text)
	}
	why, err := j.judge(ctx, s, sj, ev)
	sj.MS = time.Since(start).Milliseconds()
	version := "v" + strconv.Itoa(sj.Version)
	if err == nil {
		for _, e := range ev.Events {
			sj.Events = append(sj.Events, e.JudgedEvent)
		}
		ev.Items = sj.Items
		if werr := writeEvidence(EvidencePath(j.home, s.ID, version), ev); werr != nil {
			why, err = "write", werr
		}
	}
	if err != nil {
		// 반쯤 된 판정은 남기지 않는다. 다음 실행에서 처음부터 다시 한다.
		sj.Failed, sj.Events, sj.Items = why, []ledger.JudgedEvent{}, []ledger.JudgedItem{}
		ev.Failure = err.Error()
		_ = writeEvidence(EvidencePath(j.home, s.ID, "failed"), ev)
	} else {
		_ = os.Remove(EvidencePath(j.home, s.ID, "failed"))
	}
	if lerr := ledger.Append(j.home, ledger.Row{Event: ledger.SessionJudgeEvent, Moment: "judge-sessions", SessJudge: sj}, now); lerr != nil {
		return fmt.Errorf("원장 쓰기 실패: %w", lerr)
	}
	s.Failure = nil
	if err != nil {
		s.Failure = sj
	}
	if err == nil {
		s.Judged, s.JudgedAt, s.State = sj, now, StateDone
	} else if s.Judged == nil {
		s.State = StateFailed
	}
	return err
}

func writeEvidence(path string, ev *Evidence) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

func (j *Judge) ask(ctx context.Context, sj *ledger.SessionJudge, in string) (string, string, error) {
	sj.Calls++
	out, err := judge.RunIsolated(ctx, j.cfg.SessionJudge.Command, j.cfg.SessionJudge.Timeout, in)
	switch {
	case judge.IsTimeout(err):
		return "", "timeout", err
	case err != nil:
		return "", "command", err
	}
	return out, "", nil
}

// judge 는 조각마다 1차로 묻고, 찾은 사건마다 2차로 묻는다. 돌려주는 글은 실패의 종류다.
func (j *Judge) judge(ctx context.Context, s *Session, sj *ledger.SessionJudge, ev *Evidence) (string, error) {
	c := j.cfg.SessionJudge
	entries := s.Rec.Entries
	chunks := split(s.Rec, c.ChunkChars)
	done := map[firstEvent]bool{}
	answers := map[string][]string{} // 필수 항목 → 조각마다의 답
	for n, ch := range chunks {
		in, list := s.firstInput(j.cfg, j.items, j.reg, chunks, n, c.ChunkChars)
		out, why, err := j.ask(ctx, sj, in)
		if err != nil {
			return why, err
		}
		a, err := parseFirst(out)
		if err != nil {
			return "answer", err
		}
		given := map[string]string{}
		for _, it := range a.Items {
			if _, dup := given[it.ID]; !dup && slices.Contains([]string{ledger.VerdictKept, ledger.VerdictViolated, ledger.VerdictNA}, it.Verdict) {
				given[it.ID] = it.Verdict
			}
		}
		saw := map[string]bool{}
		for _, it := range list {
			saw[it.id] = true
			if it.must {
				v := given[it.id]
				if v == "" {
					v = ledger.VerdictUnanswered
				}
				answers[it.id] = append(answers[it.id], v)
			}
		}
		for _, fe := range *a.Events {
			at := place(fe.Ref, entries)
			if at >= 0 && at < ch.from {
				continue // 참고로 붙인 앞 조각의 것이다. 그 조각에서 이미 물었다
			}
			if !saw[fe.Item] {
				fe.Item = ""
			}
			e := EvidenceEvent{Quote: fe.Quote, Description: fe.Description, FirstItem: fe.Item}
			known := fe.Kind == ledger.KindUserCorrection || fe.Kind == ledger.KindRuleViolation
			if known {
				e.Kind = fe.Kind
			}
			if at < 0 || at > ch.to || !known {
				// 기록에 없는 자리나 모르는 종류다. 확인할 수 없으므로 갈래에 넣지 않는다.
				e.Bucket, e.Why = ledger.BucketDisputed, ledger.WhyBadRef
				ev.Events = append(ev.Events, e)
				continue
			}
			if done[fe] {
				continue // 글자까지 같은 답이다
			}
			done[fe] = true
			wrong := fe.Action
			if trimmed(wrong) == "" && fe.Kind == ledger.KindRuleViolation {
				wrong = fe.Ref // 위반은 드러난 자리가 곧 잘못한 행동이다
			}
			act := place(wrong, entries)
			basis, hidden := s.basis(fe, at, act)
			if hidden {
				// 에이전트가 보지 못한 가지의 말을 어겼다는 지목이다. 인정하지 않고 다시 묻지도 않는다.
				e.UUID, e.Action, e.TS = entries[at].UUID, entries[act].UUID, formatTS(entries[act].Time)
				e.Bucket, e.Why, e.Model = ledger.BucketDisputed, ledger.WhyUnseenBasis, entries[act].Model
				if fe.Item != "" {
					e.Picks = []string{fe.Item}
				}
				ev.Events = append(ev.Events, e)
				continue
			}
			if fe.Basis = ""; basis >= 0 {
				fe.Basis = loose(ref(basis))
			}
			if act > at || (act >= 0 && entries[act].Kind == claudecode.EntryUser) {
				act = -1 // 드러난 뒤의 것이나 사용자의 말은 잘못한 행동일 수 없다
			}
			if act >= 0 && fe.Kind == ledger.KindUserCorrection && entries[act].Began.After(entries[at].Time) {
				act, e.LateAction = -1, true // 교정을 보낼 때 아직 없던 행동은 그 교정이 고친 잘못일 수 없다
			}
			if act >= 0 && !s.Rec.Shares(entries[act], entries[at]) {
				act, e.UnseenAction = -1, true // 그 말이 있는 가지에는 없는 행동이다
			}
			e.UUID, e.TS = entries[at].UUID, formatTS(entries[at].Time)
			if act >= 0 {
				e.Action, e.TS = entries[act].UUID, formatTS(entries[act].Time)
			}
			e.Model = modelOf(entries, at, act)
			e.QuoteFound = trimmed(fe.Quote) != "" && strings.Contains(entries[at].Text, trimmed(fe.Quote))
			if why, err := j.confirm(ctx, s, sj, fe, at, act, saw, &e); err != nil {
				return why, err
			}
			ev.Events = merge(ev.Events, e)
		}
	}
	sj.Items = settle(answers, ev.Events, j.reg.final)
	return "", nil
}

// basis 는 위반이 어긴 사용자의 말의 자리다. 에이전트가 행동 전에 본 말일 때만 돌려주고, 아니면 -1 이다.
// 1차가 적은 자리 하나가 틀렸다고 사건을 버리지 않는다. 다른 가지의 말이면 같은 글을 본 자리로 바꾼다.
// hidden 은 다른 가지의 말이고 같은 글도 본 적이 없으며 어긴 항목도 없어, 지목을 받아들일 근거가 없는 것이다.
func (s *Session) basis(fe firstEvent, at, act int) (i int, hidden bool) {
	entries := s.Rec.Entries
	if act < 0 || entries[act].Kind == claudecode.EntryUser {
		return -1, false
	}
	violation := fe.Kind == ledger.KindRuleViolation
	i = at // 다른 가지의 말을 그 뒤의 행동에 대한 교정이라고 적었으면, 교정이 아니라 근거다
	if violation {
		i = place(string(fe.Basis), entries)
	} else if act < at {
		return -1, false
	}
	switch {
	case i < 0 || entries[i].Kind != claudecode.EntryUser:
		return -1, false
	case !s.Rec.Shares(entries[i], entries[act]):
		for k := act - 1; k >= 0; k-- {
			if entries[k].Kind == claudecode.EntryUser && trimmed(entries[k].Text) == trimmed(entries[i].Text) && s.Rec.Shares(entries[k], entries[act]) {
				return k, false
			}
		}
		return -1, !violation || fe.Item == ""
	case i > act || !violation:
		return -1, false // 행동 뒤의 말이다
	}
	return i, false
}

// merge 는 사건을 더한다. 잘못한 행동과 확정한 항목이 모두 같으면 같은 사건이라 하나로 합치고, 종류가 다르면 교정으로 둔다.
// 다루는 항목이 없는 사건은 서로 같은 것인지 알 수 없어 합치지 않는다. 행동을 모르면 드러난 자리로 견준다.
func merge(events []EvidenceEvent, e EvidenceEvent) []EvidenceEvent {
	same := func(o EvidenceEvent) bool {
		return o.Bucket != ledger.BucketDisputed && o.Item == e.Item && o.Action == e.Action && (e.Action != "" || o.UUID == e.UUID)
	}
	i := -1
	if e.Bucket != ledger.BucketDisputed && e.Item != "" {
		i = slices.IndexFunc(events, same)
	}
	if i < 0 {
		return append(events, e)
	}
	o := events[i]
	both := o.AlsoViolation || o.Kind != e.Kind
	if o.Kind != ledger.KindUserCorrection && e.Kind == ledger.KindUserCorrection {
		e, o = o, e
	}
	o.AlsoViolation = both
	o.Unfit, o.ThenCut = max(o.Unfit, e.Unfit), max(o.ThenCut, e.ThenCut)
	o.LaterCut, o.RemovedCut = max(o.LaterCut, e.LaterCut), max(o.RemovedCut, e.RemovedCut)
	o.LateAction = o.LateAction || e.LateAction
	o.UnseenAction = o.UnseenAction || e.UnseenAction
	if o.FirstVoid == "" {
		o.FirstVoid = e.FirstVoid
	}
	o.Also = append(append(o.Also, e.Description), e.Also...)
	events[i] = o
	return events
}

// confirm 은 사건 하나를 다시 물어 갈래를 정한다. at 은 드러난 자리, act 는 잘못한 행동의 자리(모르면 -1)다.
func (j *Judge) confirm(ctx context.Context, s *Session, sj *ledger.SessionJudge, fe firstEvent, at, act int, saw map[string]bool, e *EvidenceEvent) (string, error) {
	entries, c := s.Rec.Entries, j.cfg.SessionJudge
	when := entries[at]
	var action *claudecode.Entry
	if act >= 0 {
		when, action = entries[act], &entries[act]
	}
	cwd := s.cwd(when)
	// 범위는 그때 훅이 썼을 것과 같아야 한다. 좁으면 있는 항목을 못 찾아 "미등록"이 된다.
	q := lookup.Query{Text: fe.Description, Scopes: claudecode.Scopes(j.cfg, cwd),
		Budget: math.MaxInt32, Today: when.Seen.Local().Format(time.DateOnly)}
	about, words, err := matches(j.ix, j.cfg, q)
	if err != nil {
		return "search", err
	}
	// 지금은 지워진 항목도 그때 있었으면 막을 수 있던 것이다. 빼면 "미등록"이 된다. 글은 그때의 것을 쓴다.
	find := func(id string) *item.Item {
		if g := j.reg.gone[id]; g != nil && j.items[id] == nil {
			return g.text(when.Seen)
		}
		return j.items[id]
	}
	// absent 는 지금 없는 항목이 그때도 없었는가다. 생긴 때를 모르면 지금 있는 항목과 같이 후보에 두고 "기준 모름"이 되게 한다.
	absent := func(id string) bool {
		g := j.reg.gone[id]
		if g == nil || j.items[id] != nil {
			return false
		}
		yes, known := g.existed(when.Seen)
		return known && !yes
	}
	// 그때 없던 항목은 막을 수 없었다. 나중 항목이 더 꼭 맞아도 그때 있던 항목을 밀어내지 않게 따로 묻는다.
	registeredLater := func(id string) bool {
		if _, ok := lastBefore(s.delivered[id], when.Seen); ok {
			return false
		}
		yes, known := j.reg.before(id, when.Seen)
		return known && !yes
	}
	// 훅이 그 행동 전에 넣은 항목은 넣었다는 사실이 걸린다는 증거다. 어긴 폴더가 조건 밖이어도 뺄 수 없다.
	fits := func(it *item.Item) bool {
		return hooked(s.known(it.ID, when), when.Seen) || applies(j.cfg, it, cwd)
	}
	// 조건이 맞지 않는 항목은 어차피 빠지므로, 낱말 후보의 자리를 쓰지 않게 고를 때 거른다.
	fitsID := func(id string) bool { it := find(id); return it != nil && fits(it) }
	// 전달된 항목은 아래에서 모두 들므로 자리를 쓰지 않는다. 나중에 등록된 항목은 상한을 따로 두어 그때 있던 항목을 밀어내지 않게 한다.
	delivered := func(id string) bool { return s.delivered[id] != nil }
	var late []string
	words = slices.DeleteFunc(words, func(id string) bool {
		if !delivered(id) && registeredLater(id) {
			late = append(late, id)
			return true
		}
		return delivered(id)
	})
	words, thenCut := top(words, c.Candidates, fitsID)
	late, laterCut := top(late, laterTop, fitsID)
	pastAbout, past, removedCut, err := j.old.find(j.cfg, q, func(id string) (bool, bool) { return j.reg.before(id, when.Seen) }, delivered, fitsID)
	if err != nil {
		return "search", err
	}
	var then, later, unfit []*item.Item
	add := func(id string) {
		it := find(id)
		if it == nil || absent(id) || slices.Contains(then, it) || slices.Contains(later, it) || slices.Contains(unfit, it) {
			return
		}
		switch {
		case !fits(it):
			unfit = append(unfit, it)
		case registeredLater(id):
			later = append(later, it)
		default:
			then = append(then, it)
		}
	}
	for _, id := range slices.Concat(about, words, late, pastAbout, past) {
		add(id)
	}
	for id := range s.delivered { // 검색이 놓쳤어도 이 세션이 받은 항목은 모두 후보다. 1차가 고른 항목도 여기 든다
		add(id)
	}
	for _, l := range [][]*item.Item{then, later} {
		slices.SortFunc(l, func(a, b *item.Item) int { return strings.Compare(a.ID, b.ID) })
	}
	out, why, err := j.ask(ctx, sj, s.confirmInput(j.cfg, j.reg, at, act, fe, then, later))
	if err != nil {
		return why, err
	}
	a, err := parseConfirm(out)
	if err != nil {
		return "answer", err
	}
	e.Real, e.SecondItem, e.SecondLater, e.Reason = a.Real, a.Item, a.Later, a.Reason
	e.Unfit, e.ThenCut, e.LaterCut, e.RemovedCut = len(unfit), len(thenCut), len(laterCut), len(removedCut)
	// 그 행동을 막을 수 없었던 항목을 고른 1차의 선택은 무효다. 갈린 것으로 치지 않고 2차의 답을 그대로 쓴다.
	in := func(l []*item.Item, id string) bool {
		return slices.ContainsFunc(l, func(it *item.Item) bool { return it.ID == id })
	}
	// 두 답이 고른 id 가 달라도, 하나가 다른 하나에 합쳐진 것이면 같은 항목이다.
	second := a.Item
	if second == "" && in(later, a.Later) {
		second = a.Later
	}
	same := fe.Item != "" && second != "" && second != fe.Item && j.reg.final(second) == j.reg.final(fe.Item)
	if it := find(fe.Item); it != nil {
		switch {
		case registeredLater(fe.Item):
			e.FirstVoid = ledger.VoidRegisteredLater
		case absent(fe.Item) && !same:
			e.FirstVoid = ledger.VoidRemovedEarlier
		case !fits(it):
			e.FirstVoid = ledger.VoidNotApplicable
		}
	}
	offered := a.Item == "" || in(then, a.Item) || in(later, a.Item)
	void := e.FirstVoid != ""
	pick, agree := a.Item, void || fe.Item == ""
	switch {
	case same && !void:
		// 앞서 전달된 쪽으로 센다. 2차가 고른 것이 전달되지 않았으면, 1차의 것은 그때 있던 항목이므로 그것을 쓴다.
		pick, agree = second, true
		if _, ok := lastBefore(s.known(second, when), when.Began); !ok {
			pick = fe.Item
		}
	case in(then, a.Item):
		// 1차는 전달된 항목만 보았다. 그래서 1차가 "없음"이라 하고 2차가 1차에 없던 항목을 고른 것은 갈린 것이 아니다.
		agree = void || a.Item == fe.Item || (fe.Item == "" && !saw[a.Item])
	case a.Item == "" && in(later, a.Later):
		pick = a.Later // 그때 있던 것은 없다고 했다. 1차도 그렇게 보았으면 어느 쪽이든 미등록이다
	}
	if !*a.Real || !offered || !agree {
		// 까닭만 나눠 적고 갈래는 바꾸지 않는다. 적용 대상이 아니라는 답은 항목의 문구가 모호한 탓일 수도, 판정의 오류일 수도 있어 사람이 가린다.
		e.Bucket = ledger.BucketDisputed
		for _, id := range []string{fe.Item, pick} {
			if find(id) != nil && !slices.Contains(e.Picks, id) { // 없는 id 는 모델이 지어낸 글일 수 있어 원장에 적지 않는다
				e.Picks = append(e.Picks, id)
			}
		}
		scope := ""
		if !void && a.Item == "" { // 다른 항목을 골랐으면 그것이 갈린 까닭이다
			scope = a.notApplied(fe.Item)
		}
		switch {
		case !offered:
			e.Why = ledger.WhyBadAnswer
		case scope != "" && (*a.Real || fe.Kind == ledger.KindRuleViolation): // 걸리지 않는 규칙은 어길 수 없으므로 위반이 아니라는 답과 함께 온다
			e.Why, e.NotApplied = ledger.WhyNotApplicable, scope
		case !*a.Real:
			e.Why = ledger.WhyNotReal
		case fe.Item == "":
			e.Why = ledger.WhyFirstMissed
		case a.Item == "":
			e.Why = ledger.WhyItemDenied
		default:
			e.Why = ledger.WhyOtherItem
		}
		return "", nil
	}
	e.Item, e.Removed = pick, j.reg.removal(pick)
	// 뽑힌 항목의 출처는 상한이 알맞은지 보려는 것이라, 2차가 고른 것(second)으로 적는다.
	if pick != "" {
		switch {
		case in(later, second):
			e.ItemList = ledger.ListLater
		case j.items[second] == nil:
			e.ItemList = ledger.ListRemoved
		default:
			e.ItemList = ledger.ListThen
		}
		e.ItemVia = ledger.ViaAbout
		if delivered(second) {
			e.ItemVia = ledger.ViaDelivered
		} else {
			for _, l := range []struct {
				ids   []string
				limit int
			}{{words, c.Candidates}, {late, laterTop}, {past, removedTop}} {
				if n := rank(l.ids, second, fitsID); n > 0 {
					e.ItemVia, e.ItemRank, e.ItemLimit = ledger.ViaWords, n, l.limit
				}
			}
		}
	}
	got := map[string][]delivery{pick: s.known(pick, when)}
	e.Bucket, e.Why, e.ItemChanged = classify(find(pick), action, len(then)+len(later), got, j.reg)
	e.LookupOnly = e.Bucket == ledger.BucketDelivered && !hooked(got[pick], action.Began)
	if action != nil && e.Bucket != ledger.BucketDelivered {
		if _, ok := lastBefore(s.delivered[pick], action.Began); ok {
			// 버려진 가지에서만 전달됐다. 되감은 뒤의 에이전트는 못 봤지만, 그때 있던 항목인 것은 확실하다.
			e.Bucket, e.Why, e.UnseenDelivery = ledger.BucketNotDelivered, "", true
		}
	}
	return "", nil
}

// rank 는 top 이 고른 것 가운데 id 의 순번(1부터)이다. 조건이 맞지 않는 것은 자리를 쓰지 않으므로 세지 않는다. 없으면 0 이다.
func rank(kept []string, id string, fits func(id string) bool) int {
	n := 0
	for _, k := range kept {
		if fits(k) {
			n++
			if k == id {
				return n
			}
		}
	}
	return 0
}

// settle 은 조각마다의 답을 필수 항목별 판정 하나로 모으고 확인된 사건과 맞춘다.
// 어김은 두 번째 물음에서도 그 항목을 어긴 사건으로 확인됐을 때만이고, 한쪽만 어김이면 갈림이다.
// final 은 항목의 내용이 끝내 합쳐진 항목이다. 그것이 같으면 같은 항목이라, 한 짝의 어김을 다른 짝의 사건이 확인해 준다.
func settle(answers map[string][]string, events []EvidenceEvent, final func(string) string) []ledger.JudgedItem {
	confirmed, group, blamed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range events {
		if e.Bucket == ledger.BucketDelivered {
			confirmed[e.Item], group[final(e.Item)] = true, true
		}
	}
	for id, vs := range answers {
		if slices.Contains(vs, ledger.VerdictViolated) {
			blamed[final(id)] = true
		}
	}
	out := []ledger.JudgedItem{}
	for id, vs := range answers {
		v := ledger.VerdictNA
		for _, w := range []string{ledger.VerdictViolated, ledger.VerdictUnanswered, ledger.VerdictKept} {
			if slices.Contains(vs, w) {
				v = w
				break
			}
		}
		if f := final(id); v == ledger.VerdictViolated && !group[f] || v != ledger.VerdictViolated && confirmed[id] && !blamed[f] {
			v = ledger.VerdictSplit
		}
		out = append(out, ledger.JudgedItem{ID: id, Verdict: v})
	}
	slices.SortFunc(out, func(a, b ledger.JudgedItem) int { return strings.Compare(a.ID, b.ID) })
	return out
}

package audit

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
)

const (
	topItems      = 10 // 글에 보이는 항목과 실패의 수. JSON 에는 모두 있다
	disputedWarn  = 30 // 불일치의 비율(%)이 이 이상이면 경고한다(잠정)
	disputedLeast = 5  // 답이 이만큼은 있어야 비율을 본다
)

// Verdicts 는 필수 항목 판정의 수다.
type Verdicts struct {
	Kept       int `json:"kept"`
	Violated   int `json:"violated"`
	Split      int `json:"split"`
	NA         int `json:"na"`
	Unanswered int `json:"unanswered"`
}

func (v *Verdicts) add(verdict string) {
	switch verdict {
	case ledger.VerdictKept:
		v.Kept++
	case ledger.VerdictViolated:
		v.Violated++
	case ledger.VerdictSplit:
		v.Split++
	case ledger.VerdictNA:
		v.NA++
	default:
		v.Unanswered++
	}
}

// whyUnrecorded 는 까닭을 적지 않던 때의 불일치다.
const whyUnrecorded = "unrecorded"

// counts 는 정해진 값마다의 수다.
type counts map[string]int

func (c *counts) add(k string) {
	if *c == nil {
		*c = counts{}
	}
	(*c)[k]++
}

// disputeNames 와 scopeNames 는 보고서에 적는 순서와 이름이다.
var (
	disputeNames = [][2]string{{ledger.WhyNotApplicable, "적용 대상이 아니라고 봄"}, {ledger.WhyItemDenied, "다루지 않는다고 봄"}, {ledger.WhyOtherItem, "다른 항목을 고름"},
		{ledger.WhyFirstMissed, "1차가 놓친 항목을 고름"}, {ledger.WhyNotReal, "사건이 아니라고 봄"}, {ledger.WhyBadAnswer, "확인할 수 없는 답"},
		{ledger.WhyUnseenBasis, "에이전트가 보지 못한 말을 근거로 함"}, {ledger.WhyBadRef, "기록에 없는 자리나 모르는 종류"}, {whyUnrecorded, "까닭이 적히지 않음"}}
	scopeNames = [][2]string{{ledger.ScopeModel, "모델"}, {ledger.ScopeAgent, "역할"}, {ledger.ScopeRepo, "저장소"}, {ledger.ScopeAction, "동작"}, {ledger.ScopePath, "경로"}, {ledger.ScopeOther, "그 밖"}}
)

// text 는 0 이 아닌 수를 names 의 순서로 적는다.
func (c counts) text(names [][2]string) string {
	var out []string
	for _, n := range names {
		if c[n[0]] > 0 {
			out = append(out, fmt.Sprintf("%s %d", n[1], c[n[0]]))
		}
	}
	return strings.Join(out, ", ")
}

// Bucket 은 기간 하나의 집계다.
// 사건은 그 사건의 시각으로, 필수 항목의 판정은 세션이 끝난 시각으로 기간에 넣는다.
// 세션은 활동한 기간마다 센다. 그래서 기간을 넘는 세션이 있으면 기간별 세션 수의 합은 전체보다 크다.
type Bucket struct {
	Label          string            `json:"label"`
	Targets        int               `json:"targets"`               // 대상 세션
	Judged         int               `json:"judged"`                // 그중 판정한 세션
	Unreadable     int               `json:"unreadable"`            // 그중 기록을 읽지 못한 세션
	OnePrompt      int               `json:"unreadable_one_prompt"` // unreadable 가운데 프롬프트가 한 번 이하인 것. 자동 실행이 섞였을 수 있다
	Coverage       int               `json:"coverage_percent"`
	Failed         int               `json:"failed"` // 마지막 시도가 실패해 다시 해야 하는 세션
	Delivered      int               `json:"delivered"`
	Changed        int               `json:"delivered_changed"`     // delivered 가운데 전달한 뒤에 항목 파일이 바뀐 것
	LookupOnly     int               `json:"delivered_lookup_only"` // delivered 가운데 훅이 넣은 적 없이 조회로만 본 것
	NotDelivered   int               `json:"not_delivered"`
	Unregistered   int               `json:"unregistered"`
	NoCandidate    int               `json:"unregistered_no_candidate"` // unregistered 가운데 견줄 후보가 하나도 없던 것
	NoneMatched    int               `json:"unregistered_none_matched"` // unregistered 가운데 후보가 모두 아니라고 한 것
	TimeUnknown    int               `json:"time_unknown"`
	NoAction       int               `json:"time_unknown_no_action"` // time_unknown 가운데 잘못한 행동을 가리키지 못한 것
	LateAction     int               `json:"late_action"`            // 찾은 것(사건과 불일치) 가운데 교정을 보낸 뒤에 시작한 행동을 가리켜 그 지목을 무효로 한 것
	UnseenAction   int               `json:"unseen_action"`          // 찾은 것 가운데 되감기로 갈라진 다른 가지의 행동을 가리켜 그 지목을 무효로 한 것
	UnseenDelivery int               `json:"unseen_delivery"`        // not_delivered 가운데 되감아 버린 가지에서만 전달된 것
	Disputed       int               `json:"disputed"`
	FirstMissed    int               `json:"disputed_first_missed"`                // disputed 가운데 1차가 놓친 전달된 항목을 2차가 고른 것
	DisputedBy     counts            `json:"disputed_by,omitempty"`                // disputed 의 까닭 → 수
	NotFor         counts            `json:"disputed_not_applicable_by,omitempty"` // disputed 가운데 2차가 1차의 항목을 적용 대상이 아니라고 본 것: 무엇 때문인가 → 수
	DisputedRate   int               `json:"disputed_percent"`                     // 찾은 것(사건과 불일치) 가운데 불일치
	Incidents      int               `json:"incidents"`                            // 세 갈래와 기준 모름의 합. 불일치는 넣지 않는다
	PerSession     float64           `json:"incidents_per_session"`
	Corrections    int               `json:"user_corrections"`          // incidents 가운데 사용자 교정
	Violations     int               `json:"rule_violations"`           // incidents 가운데 알려진 규칙 위반
	Both           int               `json:"also_violation"`            // 사용자 교정 가운데 위반으로도 잡힌 것
	Unmerged       int               `json:"same_action_unmerged"`      // 교정과 위반이 함께 남은 행동의 수. 한쪽에 항목이 없어 합치지 못한 것이라, 같은 잘못이 두 건일 수 있다
	FirstVoid      int               `json:"first_void"`                // 찾은 것(사건과 불일치) 가운데 1차의 항목 선택이 무효라 2차의 답을 쓴 것
	VoidRemoved    int               `json:"first_void_removed"`        // first_void 가운데 그 행동 전에 지워진 항목을 고른 것
	Removed        int               `json:"removed_item"`              // incidents 가운데 다루는 항목이 판정할 때 이미 지워져 있던 것
	RemovedBy      map[string]counts `json:"removed_item_by,omitempty"` // removed_item 을 지워진 항목이 어떻게 됐는가 → 갈래 → 수로 나눈 것
	VoidLater      int               `json:"first_void_later"`          // first_void 가운데 그 행동 뒤에 등록된 항목을 고른 것
	Unfit          int               `json:"unfit_candidates"`          // 조건이 맞지 않아 2차 후보에서 뺀 항목. 찾은 것마다 센 합이다
	ItemVia        counts            `json:"item_via,omitempty"`        // incidents 가운데 다루는 항목이 있는 것: 2차가 고른 항목이 후보에 든 까닭 → 수(합쳐진 짝에서는 다루는 항목과 다를 수 있다). delivered 는 행동 뒤의 전달도 든다. 적지 않던 때의 것은 unrecorded
	NearLimit      int               `json:"item_near_limit"`           // item_via 의 words 가운데 2차가 고른 항목의 순번이 상한의 마지막 4분의 1 안인 것
	Flagged        int               `json:"flagged_item"`              // incidents 가운데 다루는 항목에 풀리지 않은 표시(틀렸거나 낡음)가 달린 것
	FlaggedBy      counts            `json:"flagged_item_by,omitempty"` // flagged_item 의 갈래 → 수
	FlaggedItems   int               `json:"flagged_violated"`          // items 의 violated 가운데 그런 표시가 달린 항목의 것
	OutOfScope     int               `json:"out_of_scope"`              // 적용 대상이 아닌 모델(설정의 model_scope)의 사건. 위의 어느 수에도 들지 않는다
	OutDisputed    int               `json:"out_of_scope_disputed"`     // 같은 까닭으로 뺀 불일치
	OutItems       int               `json:"out_of_scope_items"`        // 같은 까닭으로 뺀 필수 항목 판정
	ScopeUnknown   int               `json:"scope_model_unknown"`       // model_scope 가 있는데 모델이나 고른 항목을 몰라 가리지 못하고 센 사건과 불일치
	Items          Verdicts          `json:"items"`
}

func (b *Bucket) event(e ledger.JudgedEvent, flagged bool) {
	b.Unfit += e.Unfit
	if e.UnseenAction {
		b.UnseenAction++
	}
	if e.UnseenDelivery {
		b.UnseenDelivery++
	}
	if e.LateAction {
		b.LateAction++
	}
	if e.FirstVoid != "" {
		b.FirstVoid++
		switch e.FirstVoid {
		case ledger.VoidRegisteredLater:
			b.VoidLater++
		case ledger.VoidRemovedEarlier:
			b.VoidRemoved++
		}
	}
	switch e.Bucket {
	case ledger.BucketDelivered:
		b.Delivered++
		if e.ItemChanged {
			b.Changed++
		}
		if e.LookupOnly {
			b.LookupOnly++
		}
	case ledger.BucketNotDelivered:
		b.NotDelivered++
	case ledger.BucketUnregistered:
		b.Unregistered++
		switch e.Why {
		case ledger.WhyNoCandidate:
			b.NoCandidate++
		case ledger.WhyNoneMatched:
			b.NoneMatched++
		}
	case ledger.BucketTimeUnknown:
		b.TimeUnknown++
		if e.Why == ledger.WhyNoAction {
			b.NoAction++
		}
	default:
		b.Disputed++
		b.DisputedBy.add(cmp.Or(e.Why, whyUnrecorded))
		if e.NotApplied != "" {
			b.NotFor.add(e.NotApplied)
		}
		if e.Why == ledger.WhyFirstMissed {
			b.FirstMissed++
		}
		return
	}
	b.Incidents++
	if e.Item != "" {
		b.ItemVia.add(cmp.Or(e.ItemVia, whyUnrecorded))
		if e.ItemRank*4 > e.ItemLimit*3 {
			b.NearLimit++
		}
	}
	if flagged {
		b.Flagged++
		b.FlaggedBy.add(e.Bucket)
	}
	if e.Removed != "" {
		b.Removed++
		if b.RemovedBy == nil {
			b.RemovedBy = map[string]counts{}
		}
		c := b.RemovedBy[e.Removed]
		c.add(e.Bucket)
		b.RemovedBy[e.Removed] = c
	}
	if e.AlsoViolation {
		b.Both++
	}
	if e.Kind == ledger.KindUserCorrection {
		b.Corrections++
	} else {
		b.Violations++
	}
}

// bucketNames 는 갈래를 보고서에 적는 순서와 이름이다.
var bucketNames = [][2]string{{ledger.BucketDelivered, "전달됐는데 위반"}, {ledger.BucketNotDelivered, "있는데 전달 안 됨"}, {ledger.BucketUnregistered, "미등록"}, {ledger.BucketTimeUnknown, "기준 모름"}}

// removedText 는 지워진 항목이 다루는 사건을 그 항목이 어떻게 됐는가와 갈래로 나눠 적는다.
func (b *Bucket) removedText() string {
	if b.Removed == 0 {
		return ""
	}
	var out []string
	for _, k := range [][2]string{{ledger.RemovedMerged, "합쳐짐"}, {ledger.RemovedReplaced, "대체됨"}, {ledger.RemovedUnknown, "관계 모름"}} {
		if c := b.RemovedBy[k[0]]; len(c) > 0 {
			n := 0
			for _, x := range c {
				n += x
			}
			out = append(out, fmt.Sprintf("%s %d(%s)", k[1], n, c.text(bucketNames)))
		}
	}
	return ". " + strings.Join(out, ", ") + ". 갈래의 수에 들어 있다. 대체된 항목은 내용이 틀려 버린 것일 수 있다"
}

// leaveOut 은 적용 대상이 아닌 모델의 것을 센다.
func (b *Bucket) leaveOut(disputed bool) {
	if disputed {
		b.OutDisputed++
	} else {
		b.OutOfScope++
	}
}

func (b *Bucket) close() {
	if b.Targets > 0 {
		b.Coverage = b.Judged * 100 / b.Targets
	}
	if n := b.Incidents + b.Disputed; n > 0 {
		b.DisputedRate = b.Disputed * 100 / n
	}
	if b.Judged > 0 {
		b.PerSession = float64(b.Incidents) / float64(b.Judged)
	}
}

// ItemCount 는 필수 항목 하나의 판정 수다.
type ItemCount struct {
	ID string `json:"id"`
	Verdicts
}

// Failure 는 마지막 시도가 실패한 세션이다. 긴 세션이 늘 빠지는지 보려고 크기를 함께 적는다.
type Failure struct {
	Session string `json:"session"`
	Kind    string `json:"kind"`
	Chars   int    `json:"chars"` // 세션 기록의 글자 수
	Calls   int    `json:"calls"` // 실패할 때까지 부른 수
}

// Outside 는 고른 날짜 범위에 활동이 있어 센 세션의 것이지만 날짜가 범위 밖이라 세지 않은 것이다.
type Outside struct {
	Incidents int `json:"incidents"`
	Disputed  int `json:"disputed"`
	Items     int `json:"items"` // 필수 항목 판정. 세션이 끝난 날짜로 본다
	// 위의 셋 가운데 적용 대상이 아닌 모델의 것
	OutIncidents int `json:"out_of_scope_incidents,omitempty"`
	OutDisputed  int `json:"out_of_scope_disputed,omitempty"`
	OutItems     int `json:"out_of_scope_items,omitempty"`
	Sessions     int `json:"sessions"` // 사건이 범위 밖에만 있는 세션
}

// Report 는 집계 결과다. Zone 은 날짜를 묶은 시간대다.
type Report struct {
	Zone      string              `json:"zone"`
	Since     string              `json:"since,omitempty"`
	Until     string              `json:"until,omitempty"`
	Warnings  []string            `json:"warnings"`
	Total     Bucket              `json:"total"`
	By        string              `json:"by,omitempty"`
	Periods   []Bucket            `json:"periods,omitempty"`
	Split     string              `json:"split,omitempty"`
	Halves    []Bucket            `json:"halves,omitempty"`
	Items     []ItemCount         `json:"items"`
	Versions  map[int]int         `json:"versions"`               // 판 → 그 판으로 센 세션 수
	Stale     int                 `json:"stale"`                  // 판정 뒤에 늘어났거나 옛 판이라 다시 판정할 세션
	Scope     []config.ModelScope `json:"model_scope,omitempty"`  // 이 집계에 쓴 설정
	Out       []OutOfScope        `json:"out_of_scope,omitempty"` // 적용 대상이 아닌 모델이라 뺀 것을 항목마다
	Failures  []Failure           `json:"failures"`
	Median    int                 `json:"judged_median_chars"`     // 판정한 세션의 기록 글자 수의 중앙값
	NoHistory int                 `json:"judged_without_history"`  // 데이터 폴더의 이력을 읽지 못한 채 판정한 세션
	Lost      int                 `json:"removed_lost"`            // 판정할 때 옛 글을 찾지 못해 후보에서 빠진 지워진 항목. 세션마다의 수 가운데 가장 큰 것
	NoFlags   bool                `json:"flags_unknown,omitempty"` // 항목을 읽지 못해 flagged 의 수를 모름. 그때 그 수는 0 이다
	Outside   Outside             `json:"outside_range"`
	Excluded  Excluded            `json:"excluded"`
}

// Options 는 집계를 나누는 법이다. By 는 day|week 또는 빈 값, Split 은 YYYY-MM-DD 또는 빈 값이다.
type Options struct {
	By, Split   string
	MinCoverage int
	Version     int
	Scope       []config.ModelScope
	NoSuchItems []string          // Scope 에 적혔지만 없는 항목
	Flagged     map[string]bool   // 풀리지 않은 표시가 달린 항목
	FlagsErr    error             // Flagged 를 알 수 없는 까닭
	Merged      map[string]string // 지워진 항목 → 합쳐진 항목. Scope 가 옛 id 에도 걸리게 하고, 합쳐진 짝의 어김을 하나로 센다
}

// flagged 는 항목이나 그것이 합쳐져 남은 항목에 풀리지 않은 표시가 달렸는가다.
func (o Options) flagged(id string) bool { return o.Flagged[id] || o.Flagged[o.Merged[id]] }

type span struct {
	b  Bucket
	rg Range
}

// owners 는 메시지마다 어느 세션의 사건을 셀지 정한다. 이어진 세션은 앞의 메시지를 함께 가지므로 같은 잘못이 두 번 판정된다.
// 더 늦게 판정한 세션이 더 많은 원장을 보았으므로 그쪽의 것을 남긴다. 다만 불일치는 확인된 사건이 어느 세션에도 없는 메시지에서만 임자를 정한다.
func owners(sessions []*Session) map[string]*Session {
	confirmed, disputed := map[string]*Session{}, map[string]*Session{}
	for _, s := range sessions {
		if s.Judged == nil {
			continue
		}
		for _, e := range s.Judged.Events {
			m := confirmed
			if e.Bucket == ledger.BucketDisputed {
				m = disputed
			}
			for _, u := range []string{e.UUID, e.Action} {
				if o := m[u]; u != "" && (o == nil || !s.JudgedAt.Before(o.JudgedAt)) {
					m[u] = s
				}
			}
		}
	}
	maps.Copy(disputed, confirmed)
	return disputed
}

// unmerged 는 교정과 위반이 따로 남은 행동마다 그 시각을 돌려준다. 항목까지 같으면 이미 하나로 합쳐졌고, 둘 다 항목이 있으면 다른 잘못이다.
func unmerged(events []ledger.JudgedEvent) (at []string) {
	type kinds struct{ correction, violation, bare bool }
	seen := map[string]*kinds{}
	var order []ledger.JudgedEvent
	for _, e := range events {
		if e.Action == "" || e.Bucket == ledger.BucketDisputed {
			continue
		}
		k := seen[e.Action]
		if k == nil {
			k = &kinds{}
			seen[e.Action] = k
			order = append(order, e)
		}
		k.correction = k.correction || e.Kind == ledger.KindUserCorrection
		k.violation = k.violation || e.Kind == ledger.KindRuleViolation
		k.bare = k.bare || e.Item == ""
	}
	for _, e := range order {
		if k := seen[e.Action]; k.correction && k.violation && k.bare {
			at = append(at, e.TS)
		}
	}
	return at
}

func median(ns []int) int {
	if len(ns) == 0 {
		return 0
	}
	slices.Sort(ns)
	return ns[len(ns)/2]
}

// zone 은 시간대의 이름과 UTC 와의 차이다.
func zone(loc *time.Location, now time.Time) string {
	name, _ := now.In(loc).Zone()
	return name + " (UTC" + now.In(loc).Format("-07:00") + ")"
}

// Aggregate 는 훑은 세션의 판정을 모은다.
func Aggregate(sc Scanned, o Options) Report {
	r := Report{Zone: zone(sc.Range.loc(), time.Now()), Failures: []Failure{}, Since: sc.Range.Since, Until: sc.Range.Until, By: o.By, Split: o.Split, Warnings: []string{}, Items: []ItemCount{},
		Versions: map[int]int{}, Excluded: sc.Excluded, Scope: o.Scope, NoFlags: o.FlagsErr != nil}
	scope, dropped := newModelScope(o.Scope, o.Merged), outOfScope{}
	counted := map[string]bool{} // 대상 밖이 아니어서 센 것이 있는 항목
	var seen []string            // 집계한 세션의 본체 모델
	total := []*span{{b: Bucket{Label: "전체"}, rg: sc.Range}}
	var periods, halves []*span
	if o.By != "" {
		periods = spans(sc, o.By)
	}
	if o.Split != "" {
		d, _ := time.Parse("2006-01-02", o.Split)
		halves = []*span{
			{b: Bucket{Label: o.Split + " 앞"}, rg: Range{Since: sc.Range.Since, Until: earlier(d.AddDate(0, 0, -1).Format(time.DateOnly), sc.Range.Until)}},
			{b: Bucket{Label: o.Split + " 부터"}, rg: Range{Since: max(o.Split, sc.Range.Since), Until: sc.Range.Until}},
		}
	}
	all := slices.Concat(total, periods, halves)
	owner := owners(sc.Sessions)
	// on 은 그 시각이 드는 기간마다 센다. 시각을 모르면 세션이 끝난 시각으로 본다.
	// 고른 범위 밖이면 세지 않고 거짓을 돌려준다.
	on := func(ts string, s *Session, count func(*Bucket)) bool {
		d := sc.Range.day(s.End)
		if t := parseTS(ts); !t.IsZero() {
			d = sc.Range.day(t)
		}
		for _, p := range all {
			if sc.Range.has(d) && p.rg.has(d) {
				count(&p.b)
			}
		}
		return sc.Range.has(d)
	}
	var judgedChars []int
	items := map[string]*ItemCount{}
	for _, s := range sc.Sessions {
		for _, p := range all {
			if !p.rg.any(s.days) {
				continue
			}
			p.b.Targets++
			if s.Judged != nil {
				p.b.Judged++
			}
			if s.State == StateUnreadable {
				p.b.Unreadable++
				if s.Prompts <= 1 {
					p.b.OnePrompt++
				}
			}
			if s.Failure != nil {
				p.b.Failed++
			}
		}
		if f := s.Failure; f != nil {
			r.Failures = append(r.Failures, Failure{s.ID, f.Failed, f.Chars, f.Calls})
		}
		if s.State == StateGrown || s.State == StateOutdated {
			r.Stale++
		}
		if s.Judged == nil {
			continue
		}
		r.Versions[s.Judged.Version]++
		r.Lost = max(r.Lost, s.Judged.Lost)
		if s.Judged.NoHistory {
			r.NoHistory++
		}
		judgedChars = append(judgedChars, s.Judged.Chars)
		seen = append(seen, s.models()...)
		var mine []ledger.JudgedEvent
		within, outside := 0, 0
		for _, e := range s.Judged.Events {
			if o := owner[e.UUID]; o != nil && o != s {
				continue
			}
			if o := owner[e.Action]; o != nil && o != s {
				continue
			}
			disputed := e.Bucket == ledger.BucketDisputed
			scoped := scope.event(s, e)
			leave := scoped == scopeOut
			if !leave {
				mine = append(mine, e)
			}
			in := on(e.TS, s, func(b *Bucket) {
				if leave {
					b.leaveOut(disputed)
					return
				}
				b.event(e, o.flagged(e.Item))
				if scoped == scopeUnknown {
					b.ScopeUnknown++
				}
			})
			for _, id := range picks(e) {
				switch {
				case !in:
				case !leave:
					counted[id] = true
				case disputed:
					dropped.at(id).Disputed++
				default:
					dropped.at(id).Incidents++
				}
			}
			switch {
			case !in && disputed:
				r.Outside.Disputed++
				if leave {
					r.Outside.OutDisputed++
				}
			case !in:
				r.Outside.Incidents++
				outside++
				if leave {
					r.Outside.OutIncidents++
				}
			case !disputed:
				within++
			}
		}
		if outside > 0 && within == 0 {
			r.Outside.Sessions++
		}
		for _, ts := range unmerged(mine) {
			on(ts, s, func(b *Bucket) { b.Unmerged++ })
		}
		for _, it := range scope.oneViolation(s, s.Judged.Items) {
			d, out := sc.Range.day(s.End), scope.item(s, it) == scopeOut
			if !sc.Range.has(d) {
				r.Outside.Items++
				if out {
					r.Outside.OutItems++
				}
				continue
			}
			for _, p := range all {
				switch {
				case !p.rg.has(d):
				case out:
					p.b.OutItems++
				default:
					p.b.Items.add(it.Verdict)
					if it.Verdict == ledger.VerdictViolated && o.flagged(it.ID) {
						p.b.FlaggedItems++
					}
				}
			}
			if out {
				dropped.at(it.ID).Items++
				continue
			}
			counted[it.ID] = true
			if items[it.ID] == nil {
				items[it.ID] = &ItemCount{ID: it.ID}
			}
			items[it.ID].add(it.Verdict)
		}
	}
	out := func(ps []*span) (bs []Bucket) {
		for _, p := range ps {
			p.b.close()
			bs = append(bs, p.b)
		}
		return bs
	}
	r.Total, r.Periods, r.Halves = out(total)[0], out(periods), out(halves)
	for _, c := range items {
		r.Items = append(r.Items, *c)
	}
	r.Median, r.Out = median(judgedChars), dropped.list()
	slices.SortStableFunc(r.Failures, func(a, b Failure) int { return b.Chars - a.Chars })
	slices.SortFunc(r.Items, func(a, b ItemCount) int {
		for _, d := range []int{b.Violated - a.Violated, b.Split - a.Split, b.Kept - a.Kept} {
			if d != 0 {
				return d
			}
		}
		return strings.Compare(a.ID, b.ID)
	})
	r.warn(o)
	r.warnScope(o, seen, counted)
	return r
}

// earlier 는 앞선 날짜다. 빈 값은 끝이 없다는 뜻이다.
func earlier(a, b string) string {
	if b != "" && b < a {
		return b
	}
	return a
}

// spans 는 활동이 있었던 날 또는 주(월요일부터)를 순서대로 만든다.
func spans(sc Scanned, by string) []*span {
	from := map[string]Range{}
	for _, s := range sc.Sessions {
		for day := range s.days {
			d, err := time.Parse(time.DateOnly, day)
			if err != nil || !sc.Range.has(day) {
				continue
			}
			last := d
			if by == "week" {
				d = d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
				last = d.AddDate(0, 0, 6)
			}
			label := d.Format(time.DateOnly)
			// 범위의 끝에 걸친 주는 범위 안쪽만 센다.
			from[label] = Range{Since: max(label, sc.Range.Since), Until: earlier(last.Format(time.DateOnly), sc.Range.Until)}
		}
	}
	var out []*span
	for label, rg := range from {
		out = append(out, &span{b: Bucket{Label: label}, rg: rg})
	}
	slices.SortFunc(out, func(a, b *span) int { return strings.Compare(a.b.Label, b.b.Label) })
	return out
}

func (r *Report) warn(o Options) {
	t := r.Total
	add := func(f string, a ...any) { r.Warnings = append(r.Warnings, fmt.Sprintf(f, a...)) }
	switch {
	case t.Targets > 0 && t.Judged == 0:
		add("대상 세션 %d개 가운데 판정한 것이 없습니다. 아래의 0 은 사건이 없다는 뜻이 아닙니다.", t.Targets)
	case t.Targets > 0 && t.Coverage < o.MinCoverage:
		add("커버리지가 낮습니다: 대상 %d개 가운데 %d개만 판정했습니다(%d%%, 기준 %d%%).", t.Targets, t.Judged, t.Coverage, o.MinCoverage)
	}
	if n := r.Outside.Incidents - r.Outside.OutIncidents; t.Judged > 0 && t.Incidents == 0 && n > 0 {
		add("이 기간의 사건은 0건이지만, 여기 센 세션의 사건 %d건이 기간 밖에 있습니다.", n)
	}
	if t.Unreadable > 0 {
		add("기록을 읽지 못한 세션이 %d개 있습니다(파일이나 경로가 없거나 형식을 알아보지 못함). 그중 프롬프트가 한 번 이하인 것이 %d개입니다. 거기서 난 사건은 아래에 없습니다.", t.Unreadable, t.OnePrompt)
	}
	if t.Failed > 0 {
		add("마지막 판정이 실패한 세션이 %d개 있습니다. 다음 실행에서 다시 시도합니다.", t.Failed)
	}
	if t.DisputedRate >= disputedWarn && t.Incidents+t.Disputed >= disputedLeast {
		add("두 번 물은 답이 갈린 비율이 높습니다: 찾은 %d건 가운데 %d건(%d%%). 사건 수를 믿기 전에 근거 파일을 보세요.", t.Incidents+t.Disputed, t.Disputed, t.DisputedRate)
	}
	if r.NoHistory > 0 {
		add("%d개 세션은 데이터 폴더의 git 이력을 읽지 못한 채 판정했습니다. 그때 있다가 지워진 항목이 후보에서 빠져 \"미등록\"이 부풀었을 수 있습니다.", r.NoHistory)
	}
	if r.Lost > 0 {
		add("지워진 항목 %d개는 옛 글을 찾지 못해 후보에서 빠졌습니다. 그 항목이 다루던 사건은 \"미등록\"으로 세였을 수 있습니다.", r.Lost)
	}
	if o.FlagsErr != nil {
		add("항목을 읽지 못해 틀렸거나 낡았다는 표시가 풀렸는지 모릅니다: %v", o.FlagsErr)
	}
	if len(r.Versions) > 1 {
		add("서로 다른 판으로 판정한 세션이 섞여 있어 앞뒤를 견주기 어렵습니다. --rejudge 로 다시 판정하세요.")
	} else if n := len(r.Versions); n == 1 && r.Versions[o.Version] == 0 {
		add("모든 세션이 지금 설정의 판(%d)이 아닌 판으로 판정돼 있습니다.", o.Version)
	}
}

// warnScope 는 model_scope 가 뜻과 다르게 걸렸을 만한 것을 알린다. 잘못 적은 글롭은 항목의 것을 모두 빼서 나아진 것처럼 보인다.
func (r *Report) warnScope(o Options, seen []string, counted map[string]bool) {
	add := func(f string, a ...any) { r.Warnings = append(r.Warnings, fmt.Sprintf(f, a...)) }
	if len(o.NoSuchItems) > 0 {
		add("session_judge.model_scope 에 적힌 항목이 없습니다: %s. 지워진 항목이면 그 id 로 판정된 것에만 걸리고, 잘못 적었으면 아무것도 빼지 않습니다.", strings.Join(o.NoSuchItems, ", "))
	}
	slices.Sort(seen)
	if seen = slices.Compact(seen); len(seen) > 0 { // 모델을 하나도 모르면 빠지는 것도 없다
		for _, x := range unmatched(o.Scope, seen) {
			add("session_judge.model_scope 의 %s 에 적힌 %q 는 집계한 세션의 본체 모델 가운데 하나에도 맞지 않습니다. 본 모델: %s", x[0], x[1], strings.Join(seen, ", "))
		}
	}
	for _, x := range r.Out {
		if !counted[x.ID] {
			add("%s 의 것이 모두 대상 밖으로 빠졌습니다(사건 %d, 불일치 %d, 판정 %d). 그 모델의 세션이 없었는지, model_scope 를 잘못 적었는지 확인하세요.", x.ID, x.Incidents, x.Disputed, x.Items)
		}
	}
	if n := r.Total.ScopeUnknown; n > 0 {
		add("본체의 모델이나 고른 항목을 알 수 없어 model_scope 로 가리지 못하고 그대로 센 것이 %d건 있습니다(사건과 불일치).", n)
	}
}

// LowCoverage 는 대상이 있는데 판정이 없거나 기준보다 적은가다.
func (r Report) LowCoverage(min int) bool {
	return r.Total.Targets > 0 && (r.Total.Judged == 0 || r.Total.Coverage < min)
}

// Text 는 사람이 읽는 보고서다. 마크다운이고 숫자와 항목 id 만 든다.
func (r Report) Text() string {
	var b strings.Builder
	for _, w := range r.Warnings {
		b.WriteString("> 경고: " + w + "\n")
	}
	if len(r.Warnings) > 0 {
		b.WriteString("\n")
	}
	rg := "전체 기간"
	if r.Since != "" || r.Until != "" {
		rg = strings.TrimSpace(orAll(r.Since, "처음") + " 부터 " + orAll(r.Until, "지금") + " 까지")
	}
	fmt.Fprintf(&b, "# 반복 실수 집계\n\n%s. 날짜는 %s 로 묶었다\n\n", rg, r.Zone)
	t := r.Total
	fmt.Fprintf(&b, "- 세션: 대상 %d, 판정 %d (커버리지 %d%%), 읽기 실패 %d(그중 프롬프트 한 번 이하 %d), 마지막 시도 실패 %d, 다시 판정할 것 %d\n", t.Targets, t.Judged, t.Coverage, t.Unreadable, t.OnePrompt, t.Failed, r.Stale)
	fmt.Fprintf(&b, "- 사건: %d (세션당 %.2f). 사용자 교정 %d(그중 위반으로도 잡힘 %d), 알려진 규칙 위반 %d\n", t.Incidents, t.PerSession, t.Corrections, t.Both, t.Violations)
	if o := r.Outside; o != (Outside{}) {
		scoped := ""
		if len(r.Scope) > 0 {
			scoped = fmt.Sprintf("(그중 대상 밖 모델의 것 사건 %d, 불일치 %d, 판정 %d)", o.OutIncidents, o.OutDisputed, o.OutItems)
		}
		fmt.Fprintf(&b, "- 범위 밖: 사건 %d, 불일치 %d, 필수 항목 판정 %d%s. 위에 센 세션의 것이지만 날짜가 범위 밖이라 세지 않았다. 사건이 범위 밖에만 있는 세션 %d\n", o.Incidents, o.Disputed, o.Items, scoped, o.Sessions)
	}
	fmt.Fprintf(&b, "- 한 행동에 교정과 위반이 따로 남은 것: %d. 한쪽에 항목이 없어 합치지 못했고, 같은 잘못이 두 건으로 세였을 수 있다\n", t.Unmerged)
	fmt.Fprintf(&b, "- 불일치: %d (찾은 것의 %d%%). 사건 수에 넣지 않았다. 그중 1차가 놓친 전달된 항목을 2차가 고른 것 %d\n", t.Disputed, t.DisputedRate, t.FirstMissed)
	if t.Disputed > 0 {
		why := t.DisputedBy.text(disputeNames)
		if n := t.DisputedBy[ledger.WhyNotApplicable]; n > 0 {
			head := fmt.Sprintf("%s %d", disputeNames[0][1], n)
			why = strings.Replace(why, head, head+"("+t.NotFor.text(scopeNames)+")", 1) + ". 적용 대상이 아니라고 본 것은 항목의 문구가 모호한 탓인지 판정의 오류인지 근거 파일로 가린다"
		}
		fmt.Fprintf(&b, "- 불일치의 까닭: %s\n", why)
	}
	fmt.Fprintf(&b, "- 1차 선택 무효 %d: 그 행동 뒤에 등록된 항목을 고름 %d, 그 행동 전에 지워진 항목을 고름 %d, 조건이 맞지 않는 항목을 고름 %d. 2차의 답을 썼다\n", t.FirstVoid, t.VoidLater, t.VoidRemoved, t.FirstVoid-t.VoidLater-t.VoidRemoved)
	fmt.Fprintf(&b, "- 지금은 지워진 항목이 다루는 사건: %d%s\n", t.Removed, t.removedText())
	flagged := ""
	if t.Flagged > 0 {
		flagged = "(" + t.FlaggedBy.text(bucketNames) + ")"
	}
	if r.NoFlags {
		b.WriteString("- 풀리지 않은 표시가 달린 항목: 모름\n")
	} else {
		fmt.Fprintf(&b, "- 풀리지 않은 표시가 달린 항목: 사건 %d%s, 필수 항목의 어김 %d. 틀렸거나 낡았다는 표시이고 AI 도 남긴다. 갈래와 어김의 수에 들어 있다\n", t.Flagged, flagged, t.FlaggedItems)
	}
	fmt.Fprintf(&b, "- 2차가 고른 항목이 후보에 든 까닭: 전달됨 %d, 주제어 %d, 낱말 점수 %d(그중 상한의 마지막 4분의 1에서 %d), 기록 없음 %d. 다루는 항목이 있는 사건만 센다. 전달됨은 세션 전체의 전달이라 행동 뒤의 전달도 든다\n",
		t.ItemVia[ledger.ViaDelivered], t.ItemVia[ledger.ViaAbout], t.ItemVia[ledger.ViaWords], t.NearLimit, t.ItemVia[whyUnrecorded])
	fmt.Fprintf(&b, "- 조건이 맞지 않아 후보에서 뺀 항목 %d (찾은 것마다 센 합)\n", t.Unfit)
	fmt.Fprintf(&b, "- 전달됐는데 위반 %d 가운데 전달 뒤 항목이 바뀐 것: %d\n", t.Delivered, t.Changed)
	fmt.Fprintf(&b, "- 전달됐는데 위반 %d 가운데 훅이 넣은 적 없이 조회로만 본 것: %d\n", t.Delivered, t.LookupOnly)
	fmt.Fprintf(&b, "- 미등록 %d: 후보가 없던 것 %d, 후보가 모두 아니라고 한 것 %d, 행동 뒤에 등록된 것 %d. 검색이 찾지 못한 항목이 섞일 수 있다\n",
		t.Unregistered, t.NoCandidate, t.NoneMatched, t.Unregistered-t.NoCandidate-t.NoneMatched)
	fmt.Fprintf(&b, "- 기준 모름 %d: 잘못한 행동을 가리키지 못함 %d, 등록 시각을 모름 %d\n", t.TimeUnknown, t.NoAction, t.TimeUnknown-t.NoAction)
	fmt.Fprintf(&b, "- 1차가 교정을 보낸 뒤에 시작한 행동을 가리켜 무효로 한 것 %d (행동 모름으로 두었고, 찾은 것마다 센 합이다)\n", t.LateAction)
	fmt.Fprintf(&b, "- 되감기: 보지 못한 말을 근거로 한 지목 %d(불일치), 다른 가지의 행동을 가리킨 교정 %d(행동 모름), 버려진 가지에서만 전달된 항목 %d(전달로 세지 않음)\n", t.DisputedBy[ledger.WhyUnseenBasis], t.UnseenAction, t.UnseenDelivery)
	v := t.Items
	fmt.Fprintf(&b, "- 전달된 필수 항목: 지킴 %d, 어김 %d, 갈림 %d, 해당 없음 %d, 답 없음 %d\n", v.Kept, v.Violated, v.Split, v.NA, v.Unanswered)
	if len(r.Scope) > 0 {
		var ids []string
		for _, x := range r.Out {
			ids = append(ids, fmt.Sprintf("%s(사건 %d, 불일치 %d, 판정 %d)", x.ID, x.Incidents, x.Disputed, x.Items))
		}
		fmt.Fprintf(&b, "- 적용 대상이 아닌 모델: 사건 %d, 불일치 %d, 필수 항목 판정 %d. 설정의 session_judge.model_scope 로 가렸고 다른 수에는 넣지 않았다. 항목: %s\n",
			t.OutOfScope, t.OutDisputed, t.OutItems, orAll(strings.Join(ids, ", "), "없음"))
	}
	fmt.Fprintf(&b, "- 제외: %s\n", r.Excluded.Text())
	var vs []string
	for k := range r.Versions {
		vs = append(vs, fmt.Sprintf("%d판 %d개", k, r.Versions[k]))
	}
	slices.Sort(vs)
	fmt.Fprintf(&b, "- 판: %s\n\n", orAll(strings.Join(vs, ", "), "없음"))
	table := func(title string, bs []Bucket) {
		head, rule := "", "" // 열은 설정이 있을 때만 더한다
		if len(r.Scope) > 0 {
			head, rule = " 대상 밖(사건/불일치/판정) |", "---|"
		}
		fmt.Fprintf(&b, "## %s\n\n| 기간 | 대상 | 판정 | 읽기 실패 | 커버리지 | 전달됐는데 위반 | 있는데 전달 안 됨 | 미등록 | 기준 모름 | 불일치 | 사건 | 세션당 | 지킴 | 어김 | 갈림 |%s\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|%s\n", title, head, rule)
		for _, x := range bs {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d%% | %d | %d | %d | %d | %d | %d | %.2f | %d | %d | %d |", x.Label, x.Targets, x.Judged, x.Unreadable, x.Coverage,
				x.Delivered, x.NotDelivered, x.Unregistered, x.TimeUnknown, x.Disputed, x.Incidents, x.PerSession, x.Items.Kept, x.Items.Violated, x.Items.Split)
			if len(r.Scope) > 0 {
				fmt.Fprintf(&b, " %d/%d/%d |", x.OutOfScope, x.OutDisputed, x.OutItems)
			}
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	table("갈래", []Bucket{t})
	if r.Split != "" {
		table("날짜 앞뒤", r.Halves)
	}
	if r.By != "" {
		table(map[string]string{"day": "날마다", "week": "주마다(월요일부터)"}[r.By], r.Periods)
	}
	if len(r.Failures) > 0 {
		fmt.Fprintf(&b, "## 실패한 세션 (긴 순서)\n\n판정한 세션의 기록은 중앙값 %d자다.\n\n| 기록 글자 | 부른 수 | 까닭 |\n|---|---|---|\n", r.Median)
		for _, f := range r.Failures[:min(len(r.Failures), topItems)] {
			fmt.Fprintf(&b, "| %d | %d | %s |\n", f.Chars, f.Calls, f.Kind)
		}
		b.WriteString("\n")
	}
	if len(r.Items) > 0 {
		b.WriteString("## 필수 항목 (어김이 많은 순서)\n\n| 항목 | 어김 | 갈림 | 지킴 | 해당 없음 | 답 없음 |\n|---|---|---|---|---|---|\n")
		for _, i := range r.Items[:min(len(r.Items), topItems)] {
			fmt.Fprintf(&b, "| %s | %d | %d | %d | %d | %d |\n", i.ID, i.Violated, i.Split, i.Kept, i.NA, i.Unanswered)
		}
		if n := len(r.Items) - topItems; n > 0 {
			fmt.Fprintf(&b, "\n그 밖에 %d개 (--json 으로 모두 봅니다)\n", n)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func orAll(s, empty string) string {
	if s == "" {
		return empty
	}
	return s
}

// WriteReport 는 보고서를 audits/YYYY-MM-DD.md 로 쓴다. 같은 날 다시 쓰면 덮어쓴다.
func WriteReport(home string, r Report, now time.Time) (string, error) {
	p := filepath.Join(home, "audits", now.Format("2006-01-02")+".md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	return p, os.WriteFile(p, []byte(r.Text()), 0o644)
}

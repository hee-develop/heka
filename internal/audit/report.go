package audit

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/ledger"
)

const topItems = 10 // 글에 보이는 항목 수. JSON 에는 모두 있다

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

// Bucket 은 기간 하나의 집계다.
// 사건은 그 사건의 시각으로, 필수 항목의 판정은 세션이 끝난 시각으로 기간에 넣는다.
// 세션은 활동한 기간마다 센다. 그래서 기간을 넘는 세션이 있으면 기간별 세션 수의 합은 전체보다 크다.
type Bucket struct {
	Label        string   `json:"label"`
	Targets      int      `json:"targets"` // 대상 세션
	Judged       int      `json:"judged"`  // 그중 판정한 세션
	Coverage     int      `json:"coverage_percent"`
	Failed       int      `json:"failed"` // 마지막 시도가 실패한 세션
	Delivered    int      `json:"delivered"`
	NotDelivered int      `json:"not_delivered"`
	Unregistered int      `json:"unregistered"`
	TimeUnknown  int      `json:"time_unknown"`
	Disputed     int      `json:"disputed"`
	Incidents    int      `json:"incidents"` // 세 갈래와 시각 모름의 합. 불일치는 넣지 않는다
	PerSession   float64  `json:"incidents_per_session"`
	Corrections  int      `json:"user_corrections"` // incidents 가운데 사용자 교정
	Violations   int      `json:"rule_violations"`  // incidents 가운데 알려진 규칙 위반
	Items        Verdicts `json:"items"`
}

func (b *Bucket) event(e ledger.JudgedEvent) {
	switch e.Bucket {
	case ledger.BucketDelivered:
		b.Delivered++
	case ledger.BucketNotDelivered:
		b.NotDelivered++
	case ledger.BucketUnregistered:
		b.Unregistered++
	case ledger.BucketTimeUnknown:
		b.TimeUnknown++
	default:
		b.Disputed++
		return
	}
	b.Incidents++
	if e.Kind == ledger.KindUserCorrection {
		b.Corrections++
	} else {
		b.Violations++
	}
}

func (b *Bucket) close() {
	if b.Targets > 0 {
		b.Coverage = b.Judged * 100 / b.Targets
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

// Report 는 집계 결과다.
type Report struct {
	Since    string      `json:"since,omitempty"`
	Until    string      `json:"until,omitempty"`
	Warnings []string    `json:"warnings"`
	Total    Bucket      `json:"total"`
	By       string      `json:"by,omitempty"`
	Periods  []Bucket    `json:"periods,omitempty"`
	Split    string      `json:"split,omitempty"`
	Halves   []Bucket    `json:"halves,omitempty"`
	Items    []ItemCount `json:"items"`
	Versions map[int]int `json:"versions"` // 판 → 그 판으로 센 세션 수
	Stale    int         `json:"stale"`    // 판정 뒤에 늘어났거나 옛 판이라 다시 판정할 세션
	Excluded Excluded    `json:"excluded"`
}

// Options 는 집계를 나누는 법이다. By 는 day|week 또는 빈 값, Split 은 YYYY-MM-DD 또는 빈 값이다.
type Options struct {
	By, Split   string
	MinCoverage int
	Version     int
}

type span struct {
	b  Bucket
	rg Range
}

// Aggregate 는 훑은 세션의 판정을 모은다. 같은 메시지의 같은 사건은 이어진 세션의 기록에 함께 들어 있어도 한 번만 센다.
func Aggregate(sc Scanned, o Options) Report {
	r := Report{Since: sc.Range.Since, Until: sc.Range.Until, By: o.By, Split: o.Split, Warnings: []string{}, Items: []ItemCount{},
		Versions: map[int]int{}, Excluded: sc.Excluded}
	total := []*span{{b: Bucket{Label: "전체"}, rg: sc.Range}}
	var periods, halves []*span
	if o.By != "" {
		periods = spans(sc, o.By)
	}
	if o.Split != "" {
		d, _ := time.Parse("2006-01-02", o.Split)
		halves = []*span{
			{b: Bucket{Label: o.Split + " 앞"}, rg: Range{sc.Range.Since, day(d.AddDate(0, 0, -1))}},
			{b: Bucket{Label: o.Split + " 부터"}, rg: Range{o.Split, sc.Range.Until}},
		}
	}
	all := slices.Concat(total, periods, halves)
	seen := map[ledger.JudgedEvent]bool{}
	items := map[string]*ItemCount{}
	for _, s := range sc.Sessions {
		for _, p := range all {
			if !p.rg.overlaps(s.Start, s.End) {
				continue
			}
			p.b.Targets++
			if s.Judged != nil {
				p.b.Judged++
			}
			if s.LastFailed {
				p.b.Failed++
			}
		}
		if s.State == StateGrown || s.State == StateOutdated {
			r.Stale++
		}
		if s.Judged == nil {
			continue
		}
		r.Versions[s.Judged.Version]++
		for _, e := range s.Judged.Events {
			k := ledger.JudgedEvent{UUID: e.UUID, Kind: e.Kind, Item: e.Item}
			if e.Bucket == ledger.BucketDisputed {
				k.Bucket = e.Bucket // 갈린 답이 확인된 사건을 가리지 않게 따로 견준다
			}
			if e.UUID != "" && seen[k] {
				continue
			}
			seen[k] = true
			d := day(s.End)
			if t := parseTS(e.TS); !t.IsZero() {
				d = day(t)
			}
			for _, p := range all {
				if sc.Range.has(d) && p.rg.has(d) {
					p.b.event(e)
				}
			}
		}
		for _, it := range s.Judged.Items {
			d := day(s.End)
			if !sc.Range.has(d) {
				continue
			}
			for _, p := range all {
				if p.rg.has(d) {
					p.b.Items.add(it.Verdict)
				}
			}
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
	slices.SortFunc(r.Items, func(a, b ItemCount) int {
		for _, d := range []int{b.Violated - a.Violated, b.Split - a.Split, b.Kept - a.Kept} {
			if d != 0 {
				return d
			}
		}
		return strings.Compare(a.ID, b.ID)
	})
	r.warn(o)
	return r
}

// spans 는 활동이 있었던 날 또는 주(월요일부터)를 순서대로 만든다.
func spans(sc Scanned, by string) []*span {
	step := 1
	if by == "week" {
		step = 7
	}
	from := map[string]time.Time{}
	for _, s := range sc.Sessions {
		if s.Start.IsZero() {
			continue
		}
		d := s.Start.UTC().Truncate(24 * time.Hour)
		if step == 7 {
			d = d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
		}
		for ; !d.After(s.End); d = d.AddDate(0, 0, step) {
			if rg := (Range{day(d), day(d.AddDate(0, 0, step-1))}); sc.Range.overlaps(d, d.AddDate(0, 0, step-1)) {
				from[rg.Since] = d
			}
		}
	}
	var out []*span
	for k, d := range from {
		rg := Range{k, day(d.AddDate(0, 0, step-1))}
		// 범위의 끝에 걸친 주는 범위 안쪽만 센다.
		if sc.Range.Since > rg.Since {
			rg.Since = sc.Range.Since
		}
		if sc.Range.Until != "" && sc.Range.Until < rg.Until {
			rg.Until = sc.Range.Until
		}
		out = append(out, &span{b: Bucket{Label: k}, rg: rg})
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
	if t.Failed > 0 {
		add("마지막 판정이 실패한 세션이 %d개 있습니다. 다음 실행에서 다시 시도합니다.", t.Failed)
	}
	if len(r.Versions) > 1 {
		add("서로 다른 판으로 판정한 세션이 섞여 있어 앞뒤를 견주기 어렵습니다. --rejudge 로 다시 판정하세요.")
	} else if n := len(r.Versions); n == 1 && r.Versions[o.Version] == 0 {
		add("모든 세션이 지금 설정의 판(%d)이 아닌 판으로 판정돼 있습니다.", o.Version)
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
	fmt.Fprintf(&b, "# 반복 실수 집계\n\n%s (날짜는 UTC)\n\n", rg)
	t := r.Total
	fmt.Fprintf(&b, "- 세션: 대상 %d, 판정 %d (커버리지 %d%%), 마지막 시도 실패 %d, 다시 판정할 것 %d\n", t.Targets, t.Judged, t.Coverage, t.Failed, r.Stale)
	fmt.Fprintf(&b, "- 사건: %d (세션당 %.2f). 사용자 교정 %d, 알려진 규칙 위반 %d. 불일치 %d 는 따로 셌다\n", t.Incidents, t.PerSession, t.Corrections, t.Violations, t.Disputed)
	v := t.Items
	fmt.Fprintf(&b, "- 전달된 필수 항목: 지킴 %d, 어김 %d, 갈림 %d, 해당 없음 %d, 답 없음 %d\n", v.Kept, v.Violated, v.Split, v.NA, v.Unanswered)
	fmt.Fprintf(&b, "- 제외: %s\n", r.Excluded.text())
	var vs []string
	for k := range r.Versions {
		vs = append(vs, fmt.Sprintf("%d판 %d개", k, r.Versions[k]))
	}
	slices.Sort(vs)
	fmt.Fprintf(&b, "- 판: %s\n\n", orAll(strings.Join(vs, ", "), "없음"))
	table := func(title string, bs []Bucket) {
		fmt.Fprintf(&b, "## %s\n\n| 기간 | 대상 | 판정 | 커버리지 | 전달됐는데 위반 | 있는데 전달 안 됨 | 미등록 | 시각 모름 | 불일치 | 사건 | 세션당 | 지킴 | 어김 | 갈림 |\n|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n", title)
		for _, x := range bs {
			fmt.Fprintf(&b, "| %s | %d | %d | %d%% | %d | %d | %d | %d | %d | %d | %.2f | %d | %d | %d |\n", x.Label, x.Targets, x.Judged, x.Coverage,
				x.Delivered, x.NotDelivered, x.Unregistered, x.TimeUnknown, x.Disputed, x.Incidents, x.PerSession, x.Items.Kept, x.Items.Violated, x.Items.Split)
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

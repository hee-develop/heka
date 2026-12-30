package audit

import (
	"cmp"
	"path"
	"slices"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
)

// scoping 은 설정의 model_scope 로 본 것이다.
type scoping int

const (
	scopeIn      scoping = iota // 센다. 적히지 않은 항목은 늘 이것이다
	scopeUnknown                // 모델을 몰라 가릴 수 없다. 센 채로 알린다
	scopeOut                    // 적용 대상이 아닌 모델이다. 빼서 따로 보인다
)

// modelScope 는 항목마다 셀 본체 모델의 글롭이다. merged 는 지워진 항목 → 합쳐진 항목이다.
type modelScope struct {
	globs  map[string][]string
	merged map[string]string
}

func newModelScope(list []config.ModelScope, merged map[string]string) modelScope {
	m := modelScope{map[string][]string{}, merged}
	for _, x := range list {
		m.globs[x.Item] = x.Models
	}
	return m
}

// at 은 항목에 걸린 글롭이다. 지워진 항목은 제 id 에 적힌 것이 없으면 합쳐진 항목의 것을 따른다.
func (m modelScope) at(id string) ([]string, bool) {
	if g, ok := m.globs[id]; ok {
		return g, true
	}
	g, ok := m.globs[m.merged[id]]
	return g, ok
}

// about 은 사건이 그 항목이나, 합쳐져 같은 항목이 된 짝의 것인가다.
func (m modelScope) about(e ledger.JudgedEvent, id string) bool {
	last := func(x string) string { return cmp.Or(m.merged[x], x) }
	return slices.ContainsFunc(picks(e), func(x string) bool { return last(x) == last(id) })
}

// oneViolation 은 합쳐져 같은 항목이 된 필수 항목들의 어김을 하나만 남긴다. 한 규칙을 어긴 것이 여러 번 세이지 않게 한다.
// 남은 항목의 것을 먼저 두고, 없으면 앞의 것을 둔다. 대상 밖으로 빠질 것과 셀 것은 따로 묶는다.
func (m modelScope) oneViolation(s *Session, items []ledger.JudgedItem) (out []ledger.JudgedItem) {
	type group struct {
		id   string
		left bool
	}
	at := map[group]int{}
	for _, it := range items {
		if it.Verdict == ledger.VerdictViolated {
			g := group{cmp.Or(m.merged[it.ID], it.ID), m.item(s, it) == scopeOut}
			if i, ok := at[g]; ok {
				if it.ID == g.id {
					out[i] = it
				}
				continue
			}
			at[g] = len(out)
		}
		out = append(out, it)
	}
	return out
}

func (m modelScope) of(id, model string) scoping {
	globs, ok := m.at(id)
	switch {
	case !ok:
		return scopeIn
	case model == "":
		return scopeUnknown
	case slices.ContainsFunc(globs, func(g string) bool { ok, _ := path.Match(g, model); return ok }):
		return scopeIn
	}
	return scopeOut
}

// event 는 사건이나 불일치를 가린다. 불일치는 두 답이 고른 항목이 모두 대상 밖일 때만 뺀다.
// 한쪽이 걸리는 항목을 골랐으면, 대상 밖의 항목을 치워도 답은 여전히 갈려 있다.
func (m modelScope) event(s *Session, e ledger.JudgedEvent) scoping {
	ids := picks(e)
	if len(ids) == 0 {
		if len(m.globs) > 0 && e.Bucket == ledger.BucketDisputed && e.Why != ledger.WhyBadRef && len(s.Judged.Models) == 0 {
			return scopeUnknown // 고른 항목을 적지 않던 때의 불일치다
		}
		return scopeIn
	}
	model, out := s.model(e), scopeOut
	for _, id := range ids {
		out = min(out, m.of(id, model))
	}
	return out
}

// item 은 필수 항목의 판정을 가린다. 세션의 모델이 모두 대상 밖이면 어떤 판정이든 뺀다.
// 다만 그 항목의 사건이나 불일치 가운데 모델을 모르는 것이 있으면 그것을 센 것과 맞춰 판정도 센다.
// 도중에 모델이 바뀐 세션이면 그 항목의 사건(없으면 불일치)을 보고, 그것이 모두 대상 밖일 때만 뺀다.
func (m modelScope) item(s *Session, it ledger.JudgedItem) scoping {
	if _, ok := m.at(it.ID); !ok {
		return scopeIn
	}
	names := s.models()
	if len(names) == 0 || slices.ContainsFunc(s.Judged.Events, func(e ledger.JudgedEvent) bool {
		return m.about(e, it.ID) && m.of(it.ID, s.model(e)) == scopeUnknown
	}) {
		return scopeUnknown
	}
	if !slices.ContainsFunc(names, func(n string) bool { return m.of(it.ID, n) == scopeIn }) {
		return scopeOut
	}
	if it.Verdict != ledger.VerdictViolated && it.Verdict != ledger.VerdictSplit {
		return scopeIn
	}
	for _, bucket := range []string{ledger.BucketDelivered, ledger.BucketDisputed} {
		out, found := scopeOut, false
		for _, e := range s.Judged.Events {
			if e.Bucket == bucket && m.about(e, it.ID) {
				out, found = min(out, m.of(it.ID, s.model(e))), true
			}
		}
		if found {
			return out
		}
	}
	return scopeIn
}

// picks 는 사건을 다루는 항목이나, 불일치에서 두 답이 고른 항목들이다.
func picks(e ledger.JudgedEvent) []string {
	if e.Item != "" {
		return []string{e.Item}
	}
	return e.Picks
}

// model 은 잘못한 행동을 한 본체의 모델이다. 모르면 빈 값이다.
// 모델을 적지 않던 때의 줄이면 세션 기록에서 찾는다. 집계는 어차피 기록을 읽고, 자리는 uuid 로 정해진다.
func (s *Session) model(e ledger.JudgedEvent) string {
	if e.Model != "" || s.Rec == nil {
		return e.Model
	}
	at := func(uuid string) int {
		return slices.IndexFunc(s.Rec.Entries, func(x claudecode.Entry) bool { return uuid != "" && x.UUID == uuid })
	}
	act, seen := at(e.Action), at(e.UUID)
	if act < 0 && (e.Action != "" || seen < 0) {
		return ""
	}
	return modelOf(s.Rec.Entries, seen, act)
}

// models 는 판정한 세션의 본체 모델들이다.
func (s *Session) models() []string {
	if len(s.Judged.Models) > 0 || s.Rec == nil {
		return s.Judged.Models
	}
	return modelNames(s.Rec.Entries)
}

func modelNames(entries []claudecode.Entry) (names []string) {
	for _, e := range entries {
		if e.Model != "" && !slices.Contains(names, e.Model) {
			names = append(names, e.Model)
		}
	}
	return names
}

// OutOfScope 는 적용 대상이 아닌 모델의 것이라 세지 않은 수를 항목마다 적은 것이다.
type OutOfScope struct {
	ID        string `json:"id"`
	Incidents int    `json:"incidents"`
	Disputed  int    `json:"disputed"`
	Items     int    `json:"items"` // 필수 항목 판정
}

type outOfScope map[string]*OutOfScope

func (o outOfScope) at(id string) *OutOfScope {
	if o[id] == nil {
		o[id] = &OutOfScope{ID: id}
	}
	return o[id]
}

func (o outOfScope) list() (out []OutOfScope) {
	for _, x := range o {
		out = append(out, *x)
	}
	slices.SortFunc(out, func(a, b OutOfScope) int {
		return cmp.Or(b.Incidents-a.Incidents, b.Disputed-a.Disputed, b.Items-a.Items, cmp.Compare(a.ID, b.ID))
	})
	return out
}

// unmatched 는 집계에서 본 어느 모델에도 맞지 않는 글롭을 항목과 함께 돌려준다.
func unmatched(list []config.ModelScope, seen []string) (out [][2]string) {
	for _, x := range list {
		for _, g := range x.Models {
			if !slices.ContainsFunc(seen, func(n string) bool { ok, _ := path.Match(g, n); return ok }) {
				out = append(out, [2]string{x.Item, g})
			}
		}
	}
	return out
}

// MissingScopeItems 는 model_scope 에 적혔지만 지금 없는 항목의 id 다. 잘못 적으면 조용히 아무것도 빼지 않으므로 알린다.
func MissingScopeItems(home string, cfg *config.Config) (missing []string, err error) {
	if len(cfg.SessionJudge.ModelScope) == 0 {
		return nil, nil
	}
	items, err := LoadItems(home, cfg)
	if err != nil {
		return nil, err
	}
	for _, x := range cfg.SessionJudge.ModelScope {
		if items[x.Item] == nil {
			missing = append(missing, x.Item)
		}
	}
	return missing, nil
}

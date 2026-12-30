package audit

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/ledger"
)

// registry 는 항목이 언제 등록됐는지를 안다.
// exact 는 원장의 등록 줄이 말하는 시각이고, by 는 git 이력에 그 파일이 처음 담긴 시각이다.
// 은퇴 줄이 더 이르면 그 시각이다. 둘 다 등록보다 늦을 수 있으므로 by 는 "늦어도 이때는 있었다"만 말한다.
// gone 은 지금은 지워진 항목이다. err 는 이력을 읽지 못한 까닭이고, 이때 gone 은 비어 있다.
type registry struct {
	exact, by map[string]time.Time
	gone      map[string]*removed
	gaps      map[string][]gap // 지금 있는 항목이 지워져 있던 동안
	lost      int              // 지워졌는데 되살리지 못한 항목의 수
	err       error
}

// newRegistry 는 원장과 데이터 저장소의 이력을 읽는다. git 은 세션 수와 상관없이 두 번만 부른다.
func newRegistry(home string, rows []ledger.Row) registry {
	r := registry{exact: map[string]time.Time{}, by: map[string]time.Time{}}
	for _, row := range rows {
		if row.Event == "add" && row.Moment == "added" && len(row.Injected) > 0 {
			earliest(r.exact, row.Injected[0].ID, parseTS(row.TS))
		}
		if row.Event == "retire" && len(row.Injected) > 0 {
			earliest(r.by, row.Injected[0].ID, parseTS(row.TS))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cs, err := history(ctx, home)
	if err != nil {
		r.err = err // git 저장소가 아니면 원장만 쓴다
		return r
	}
	for _, c := range cs {
		if c.added {
			earliest(r.by, c.id, c.at)
		}
	}
	life := lives(cs, rows)
	if r.gone, r.lost, r.err = exhume(ctx, home, cs, rows, life); r.err != nil {
		return r
	}
	r.gaps = map[string][]gap{}
	for id, l := range life {
		if g := gaps(l); r.gone[id] == nil && len(g) > 0 {
			r.gaps[id] = g
		}
	}
	return r
}

// final 은 지워진 항목의 내용이 끝내 합쳐진 항목이다. 합쳐진 것이 아니면 그 id 그대로다.
func (r registry) final(id string) string {
	for range r.gone { // 서로를 가리켜도 끝난다
		g := r.gone[id]
		if g == nil || !g.rel.merged {
			break
		}
		id = g.rel.into
	}
	return id
}

// removal 은 지워진 항목의 내용이 어떻게 됐는가다. 지워지지 않았으면 빈 값이다.
// 합쳐진 항목이 다시 버려졌으면 그 내용도 버려진 것이다.
func (r registry) removal(id string) string {
	if r.gone[id] == nil {
		return ""
	}
	switch g := r.gone[r.final(id)]; {
	case g == nil:
		return ledger.RemovedMerged
	case g.rel.into == "":
		return ledger.RemovedUnknown
	}
	return ledger.RemovedReplaced
}

// before 는 항목이 t 전에 등록돼 있었는가다. 지워져 있던 동안이면 아니다. 알 수 없으면 known 이 거짓이다.
func (r registry) before(id string, t time.Time) (yes, known bool) {
	if g := r.gone[id]; g != nil {
		return g.existed(t)
	}
	if slices.ContainsFunc(r.gaps[id], func(g gap) bool { return !t.Before(g.from) && t.Before(g.to) }) {
		return false, true
	}
	by, seen := r.by[id]
	if seen && by.Before(t) {
		return true, true
	}
	at, ok := r.exact[id]
	if ok && at.Before(t) {
		return true, true
	}
	return false, ok && !(seen && by.Before(at)) // 등록 줄보다 먼저 있던 흔적이 있으면 처음 등록한 때를 모른다
}

// when 은 항목이 등록된 시각을 적은 글이다. git 이력만 있으면 "늦어도"를 붙이고, 알 수 없으면 "모름"이다.
func (r registry) when(id string) string {
	at, exact := r.exact[id]
	if by, ok := r.by[id]; ok && (!exact || by.Before(at)) {
		return "늦어도 " + clock(by)
	}
	if !exact {
		return "모름"
	}
	return clock(at)
}

// earliest 는 가장 이른 시각을 적는다.
func earliest(m map[string]time.Time, id string, t time.Time) {
	if old, ok := m[id]; !ok || t.Before(old) {
		m[id] = t
	}
}

// delivery 는 항목이 세션에 전달된 한 번이다. 훅이 넣었으면 그때의 파일 해시를, 조회로 받았으면 결과에 적힌 주입문의 첫 줄을 안다.
type delivery struct {
	at         time.Time
	hash, text string
	event      string // 넣은 훅의 이름. 조회로 봤으면 빈 값
	lookup     bool   // 훅이 넣은 것이 아니라 에이전트가 조회로 봄
}

// lastBefore 는 t 보다 엄격히 앞선 전달 가운데 마지막 것이다.
func lastBefore(ds []delivery, t time.Time) (last delivery, ok bool) {
	for _, d := range ds {
		if d.at.Before(t) && (!ok || d.at.After(last.at)) {
			last, ok = d, true
		}
	}
	return last, ok
}

// hooked 는 t 전에 훅이 넣은 적이 있는가다. 조회로 본 것은 치지 않는다.
func hooked(ds []delivery, t time.Time) bool {
	return slices.ContainsFunc(ds, func(d delivery) bool { return !d.lookup && d.at.Before(t) })
}

// changed 는 전달한 뒤에 항목이 바뀌었는가다. 견줄 것이 없으면 거짓이다.
func (d delivery) changed(it *item.Item) bool {
	if it == nil {
		return false
	}
	if d.hash != "" {
		return d.hash != it.Hash
	}
	first, _, _ := strings.Cut(trimmed(it.Text), "\n")
	return d.text != "" && d.text != trimmed(first)
}

// classify 는 두 번의 답이 맞은 사건의 갈래를 정한다. 모델이 아니라 시각으로만 정한다.
// act 는 잘못한 행동이고 모르면 nil 이다. 그 행동이 든 메시지를 쓰기 시작하기 전에 전달되거나 등록된 것만 "앞선" 것으로 친다.
// 그 호출의 직전 훅에서 처음 나온 글은 모델이 그 호출을 쓴 뒤에야 보였으므로 앞선 전달이 아니다.
func classify(it *item.Item, act *claudecode.Entry, candidates int, delivered map[string][]delivery, reg registry) (bucket, why string, changed bool) {
	if act == nil || act.Began.IsZero() {
		return ledger.BucketTimeUnknown, ledger.WhyNoAction, false
	}
	if it == nil {
		if candidates == 0 {
			return ledger.BucketUnregistered, ledger.WhyNoCandidate, false
		}
		return ledger.BucketUnregistered, ledger.WhyNoneMatched, false
	}
	if d, ok := lastBefore(delivered[it.ID], act.Began); ok {
		return ledger.BucketDelivered, "", d.changed(it)
	}
	switch yes, known := reg.before(it.ID, act.Began); {
	case !known:
		return ledger.BucketTimeUnknown, ledger.WhyNoRegistration, false
	case yes:
		return ledger.BucketNotDelivered, "", false
	}
	return ledger.BucketUnregistered, ledger.WhyRegisteredLater, false
}

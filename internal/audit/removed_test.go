package audit

import (
	"fmt"
	"testing"
	"time"

	"github.com/hee-develop/heka/internal/ledger"
)

func decided(moment, added, target string) ledger.Row {
	return ledger.Row{Event: "review", Moment: moment, Injected: []ledger.Injected{{ID: added}, {ID: target}}}
}

// 합쳐진 항목이 다시 합쳐졌으면 끝까지 따라가고, 대체된 곳에서는 멈춘다. 서로를 가리켜도 끝난다.
func TestMergedFollowsTheChain(t *testing.T) {
	got := Merged(t.TempDir(), []ledger.Row{decided("merge", "a", "b"), decided("merge", "b", "c"), decided("drop-new", "c", "d"), decided("drop-old", "f", "e"), decided("keep", "g", "h")})
	if s := fmt.Sprint(got); s != "map[a:c b:c]" {
		t.Errorf("합침 = %s", s)
	}
	Merged(t.TempDir(), []ledger.Row{decided("merge", "a", "b"), decided("merge", "b", "a")})
	// 다시 만들어 다른 까닭으로 지웠으면 앞의 관계는 끝난 것이다.
	again := []ledger.Row{decided("merge", "a", "b"), {Event: "retire", Injected: []ledger.Injected{{ID: "a"}}}}
	if got := Merged(t.TempDir(), again); len(got) != 0 {
		t.Errorf("지운 뒤의 관계 = %v", got)
	}
}

// 원장의 줄 앞에는 없었던 것이 확실하고, 커밋 앞에는 있었는지 모른다.
func TestRemovedLives(t *testing.T) {
	at := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	r := &removed{life: []lifeEvent{{at(2), true, true}, {at(4), false, true}, {at(6), true, false}, {at(8), false, true}, {at(9), false, false}}}
	got := ""
	for _, d := range []int{1, 3, 5, 7, 10} {
		yes, known := r.existed(at(d))
		got += fmt.Sprint(yes, known, " ")
	}
	if want := "false true true true false false true true false true "; got != want {
		t.Errorf("있던 때 = %s", got)
	}
	if !r.end().Equal(at(8)) {
		t.Errorf("지워진 때 = %s", r.end())
	}
}

// 커밋으로 돌아온 항목은 언제 돌아왔는지 모르므로 빈 기간으로 치지 않는다. 앞의 은퇴가 뒤의 재등록까지 이어지지도 않는다.
func TestGapsEndAtACommit(t *testing.T) {
	at := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	life := []lifeEvent{{at(1), true, true}, {at(2), false, true}, {at(3), true, false}, {at(6), false, true}, {at(8), true, true}}
	if got := gaps(life); fmt.Sprint(got) != fmt.Sprint([]gap{{at(6), at(8)}}) {
		t.Errorf("빈 기간 = %v", got)
	}
}

package audit

import (
	"context"
	"os/exec"
	"path"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/ledger"
)

// registry 는 항목이 언제 등록됐는지를 안다.
// exact 는 원장의 등록 줄이 말하는 시각이고, by 는 git 이력에 그 파일이 처음 담긴 시각이다.
// 커밋은 등록보다 늦을 수 있으므로 by 는 "늦어도 이때는 있었다"만 말한다.
type registry struct{ exact, by map[string]time.Time }

func newRegistry(home string, rows []ledger.Row) registry {
	r := registry{map[string]time.Time{}, map[string]time.Time{}}
	for _, row := range rows {
		if row.Event == "add" && row.Moment == "added" && len(row.Injected) > 0 {
			deliver(r.exact, row.Injected[0].ID, parseTS(row.TS))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", home, "log", "--no-renames", "--diff-filter=A", "--relative",
		"--format=%x00%cI", "--name-only", "--", "items").Output()
	if err != nil {
		return r // git 저장소가 아니면 원장만 쓴다
	}
	var at time.Time
	for _, l := range strings.Split(string(out), "\n") {
		if ts, ok := strings.CutPrefix(l, "\x00"); ok {
			at = parseTS(ts)
		} else if id, ok := strings.CutSuffix(path.Base(l), ".md"); ok && path.Dir(l) == "items" && !at.IsZero() {
			deliver(r.by, id, at)
		}
	}
	return r
}

// before 는 항목이 t 전에 등록돼 있었는가다. 알 수 없으면 known 이 거짓이다.
func (r registry) before(id string, t time.Time) (yes, known bool) {
	if by, ok := r.by[id]; ok && by.Before(t) {
		return true, true
	}
	if at, ok := r.exact[id]; ok {
		return at.Before(t), true
	}
	return false, false
}

// bucket 은 두 번의 답이 맞은 사건의 갈래를 정한다. 모델이 아니라 시각으로만 정한다.
// at 은 사건 토막의 시각, cut 은 cutoff 가 정한 시각이다.
func bucket(item string, at, cut time.Time, delivered map[string]time.Time, reg registry) string {
	if at.IsZero() {
		return ledger.BucketTimeUnknown
	}
	if item == "" {
		return ledger.BucketUnregistered
	}
	if t, ok := delivered[item]; ok && t.Before(cut) {
		return ledger.BucketDelivered
	}
	if cut.IsZero() { // 이 세션에 앞선 행동이 없는 교정. 등록 여부는 메시지의 시각으로 본다
		cut = at
	}
	switch yes, known := reg.before(item, cut); {
	case !known:
		return ledger.BucketTimeUnknown
	case yes:
		return ledger.BucketNotDelivered
	}
	return ledger.BucketUnregistered
}

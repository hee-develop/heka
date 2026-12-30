package audit

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
)

// Flagged 는 틀렸거나 낡았다는 표시가 아직 풀리지 않은, 지금 있는 항목이다.
// 표시를 푸는 줄은 원장에 없다. 표시할 때의 파일 해시가 지금과 다르면 고친 것으로,
// 등록 판정이 단 표시는 그 새 항목과의 검토에서 따로 두기로 했으면 받아들이지 않은 것으로 본다.
func Flagged(home string, cfg *config.Config, rows []ledger.Row) (map[string]bool, error) {
	if _, err := os.ReadDir(filepath.Join(home, "items")); err != nil {
		return nil, err // 폴더를 읽지 못하면 LoadItems 는 항목이 없는 것으로 본다
	}
	items, err := LoadItems(home, cfg)
	if err != nil {
		return nil, err
	}
	open := map[string][]string{} // 항목 → 풀리지 않은 표시의 까닭
	for _, r := range rows {
		switch {
		case r.Event == "flag" && len(r.Injected) > 0:
			f := r.Injected[0]
			if it := items[f.ID]; it != nil && (f.Hash == "" || f.Hash == it.Hash) {
				open[f.ID] = append(open[f.ID], f.Why)
			}
		case r.Event == "review" && r.Moment == "keep" && len(r.Injected) == 2:
			id, by := r.Injected[1].ID, "등록 판정: "+r.Injected[0].ID+" 기준으로 낡음"
			open[id] = slices.DeleteFunc(open[id], func(why string) bool { return strings.HasPrefix(why, by) })
		}
	}
	out := map[string]bool{}
	for id, why := range open {
		if len(why) > 0 {
			out[id] = true
		}
	}
	return out, nil
}

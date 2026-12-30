package audit

import (
	"slices"
	"strings"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/index"
	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/selector"
)

// applies 는 항목이 이 작업 폴더에서 연 본체에 걸리는가다. 훅과 같은 함수로 범위·저장소·에이전트를 본다.
// 동작과 경로는 그때의 값을 알 수 없어 보지 않고, 판정 명령에 글로만 보인다.
func applies(cfg *config.Config, it *item.Item, cwd string) bool {
	r := &index.Record{ID: it.ID, Scope: it.Scope, When: map[string][]string{}}
	for _, kv := range it.When.Kinds() {
		r.When[kv[0]] = append(r.When[kv[0]], kv[1])
	}
	_, repo := cfg.Locate(cwd)
	return selector.Applies(cfg, r, selector.Moment{Scopes: claudecode.Scopes(cfg, cwd), Repo: repo})
}

// cwd 는 그 토막 때의 작업 폴더다. 적혀 있지 않으면 세션을 연 폴더다.
func (s *Session) cwd(e claudecode.Entry) string {
	if e.Cwd != "" {
		return e.Cwd
	}
	return s.Rec.Cwd
}

// appliesIn 은 토막들 가운데 하나에라도 항목이 걸리는가다.
func (s *Session) appliesIn(cfg *config.Config, it *item.Item, entries []claudecode.Entry) bool {
	seen := map[string]bool{}
	for _, e := range entries {
		if c := s.cwd(e); !seen[c] {
			seen[c] = true
			if applies(cfg, it, c) {
				return true
			}
		}
	}
	return false
}

// condition 은 항목의 적용 조건을 보이는 줄이다. 없으면 빈 글이다. 순간(moment)은 언제 넣을지일 뿐이라 적지 않는다.
func condition(it *item.Item) string {
	var parts []string
	for _, c := range []struct {
		name string
		vs   []string
	}{{"저장소", it.When.Repo}, {"에이전트", it.When.Agent}, {"동작", it.When.Action}, {"경로", it.When.Path}} {
		if len(c.vs) > 0 {
			parts = append(parts, c.name+" "+strings.Join(c.vs, "|"))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "  조건: " + strings.Join(parts, ", ") + "\n"
}

// repos 는 토막들의 작업 폴더가 든 저장소의 이름이다.
func (s *Session) repos(cfg *config.Config, entries []claudecode.Entry) string {
	var names []string
	for _, e := range entries {
		if _, repo := cfg.Locate(s.cwd(e)); repo != "" && !slices.Contains(names, repo) {
			names = append(names, repo)
		}
	}
	if len(names) == 0 {
		return "모름"
	}
	return strings.Join(names, ", ")
}

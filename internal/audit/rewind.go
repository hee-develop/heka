package audit

import (
	"strings"

	"github.com/hee-develop/heka/internal/claudecode"
)

// rewind 는 대화를 앞선 자리로 되감거나 버린 가지로 돌아온 곳이다. at 은 그 뒤의 첫 토막, after 는 그 에이전트가 본 마지막 앞 토막(없으면 -1)이다.
type rewind struct {
	at, after int
	unseen    string // 앞에 적혀 있지만 보지 못한 토막들
}

// rewinds 는 기록에서 되감은 곳을 앞에서부터 모은다. 보지 못한 토막이 없으면 되감은 것으로 치지 않는다.
func rewinds(rec *claudecode.Record) []rewind {
	var out []rewind
	for i := 1; i < len(rec.Entries); i++ {
		e := rec.Entries[i]
		if e.Branch == rec.Entries[i-1].Branch {
			continue
		}
		if u := unseen(rec, i); u != "" {
			after := i - 1
			for after >= 0 && !rec.Shares(rec.Entries[after], e) {
				after--
			}
			out = append(out, rewind{i, after, u})
		}
	}
	return out
}

// unseen 은 i 번째 토막보다 앞에 있지만 그 에이전트가 보지 못한 토막들이다. 없으면 빈 글이다.
func unseen(rec *claudecode.Record, i int) string {
	var parts []string
	from := -1
	for k := 0; k <= i; k++ {
		if k < i && !rec.Shares(rec.Entries[k], rec.Entries[i]) {
			if from < 0 {
				from = k
			}
			continue
		}
		if from >= 0 {
			p := ref(from)
			if k-1 > from {
				p += "-" + ref(k-1)
			}
			parts = append(parts, p)
			from = -1
		}
	}
	return strings.Join(parts, ", ")
}

// marks 는 되감은 뒤의 첫 토막 앞에 적을 글이다.
func marks(rec *claudecode.Record) map[int]string {
	m := map[int]string{}
	for _, r := range rewinds(rec) {
		to := "처음으로"
		if r.after >= 0 {
			to = ref(r.after) + " 뒤로"
		}
		m[r.at] = "(여기서 대화를 " + to + " 되감았다. 아래의 에이전트는 토막(" + r.unseen + ")을 보지 못했다)\n"
	}
	return m
}

// known 은 토막 e 의 에이전트가 볼 수 있던 전달만 남긴다. 버려진 가지에서만 전달된 것은 뺀다.
func (s *Session) known(id string, e claudecode.Entry) (out []delivery) {
	for _, d := range s.delivered[id] {
		if s.Rec.SharesHook(d.event, d.at, e) {
			out = append(out, d)
		}
	}
	return out
}

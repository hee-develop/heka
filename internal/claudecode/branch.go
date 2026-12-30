package claudecode

import (
	"encoding/json"
	"math"
	"sort"
	"time"
)

// 세션 기록의 줄은 parentUuid 로 앞 줄을 가리킨다. 사용자가 대화를 앞선 자리로 되감으면 같은 부모에서 새 줄이 갈라져 나오고,
// 버려진 가지의 줄도 파일에 그대로 남는다. 되감은 뒤의 에이전트는 버려진 가지를 보지 못했다.
//
// 갈라졌다고 모두 되감기는 아니다. 한 메시지에서 도구를 여럿 부르면 호출과 결과가 따로 매달리고, 다음 줄은 결과 하나에만 붙는다.
// 안내(system)나 붙임(attachment), 도구가 넣은 글(isMeta)도 곁에 매달린다. 그래서 한 메시지와 그 도구 결과는 한 묶음으로 보고, 곁의 줄은 부모의 묶음으로 본다.
// 도구가 도는 동안 끼어든 에이전트의 글도 호출 옆에 매달리므로, 에이전트의 메시지에서 갈라진 것은 사용자의 말로 시작할 때만 되감기다.
// 압축한 자리는 부모가 없는 대신 logicalParentUuid 로 앞을 가리킨다.

// branch 는 갈라져 나온 가지다. hide 는 부모 가지에서 이 가지가 보지 못하는 첫 줄의 번호이고, from 은 갈라진 묶음이다. from 의 줄은 hide 뒤에 적혔어도 본 것이다.
type branch struct{ parent, hide, from int }

// spot 은 한 줄의 자리다. at 은 거기까지 읽은 줄의 가장 늦은 시각이다.
type spot struct {
	at                  time.Time
	branch, line, group int
}

type linkLine struct {
	Type      string          `json:"type"`
	UUID      string          `json:"uuid"`
	Parent    json.RawMessage `json:"parentUuid"`
	Logical   string          `json:"logicalParentUuid"`
	Sidechain bool            `json:"isSidechain"`
	Meta      bool            `json:"isMeta"`
	Timestamp time.Time       `json:"timestamp"`
}

// tree 는 줄을 차례로 받아 가지를 가른다. 묶음 0 은 첫 줄의 앞이다.
type tree struct {
	branches []branch
	spots    []spot
	of       []int          // 묶음 → 가지
	first    []int          // 묶음 → 거기 이어진 첫 묶음의 줄 번호. 없으면 0
	reply    []bool         // 묶음 → 에이전트의 메시지인가
	group    map[string]int // 줄의 uuid, 메시지 id, 도구 호출 id → 묶음
	last     int
}

func newTree() *tree {
	return &tree{branches: []branch{{}}, of: []int{0}, first: []int{0}, reply: []bool{false}, group: map[string]int{}}
}

// add 는 줄 하나를 더한다. keys 는 같은 묶음임을 알려 주는 이름(메시지 id, 도구 호출 id)이고, 이미 아는 것이 있으면 그 묶음에 든다.
func (t *tree) add(l linkLine, line int, keys []string) {
	if _, dup := t.group["u:"+l.UUID]; dup || l.UUID == "" {
		return
	}
	up := t.last // 부모를 모르면 바로 앞 줄에 이어진 것으로 본다
	var parent string
	if json.Unmarshal(l.Parent, &parent) == nil {
		if parent == "" {
			parent = l.Logical
		}
		if g, ok := t.group["u:"+parent]; ok {
			up = g
		} else if parent == "" {
			up = 0
		}
	}
	g := up
	if !l.Sidechain && !l.Meta && (l.Type == "user" || l.Type == "assistant") {
		known := false
		for _, k := range keys {
			if x, ok := t.group[k]; ok && !known {
				g, known = x, true
			}
		}
		if !known {
			b := t.of[up]
			switch {
			case t.first[up] == 0:
				t.first[up] = line
			case l.Type == "user" || !t.reply[up]:
				t.branches = append(t.branches, branch{b, t.first[up], up})
				b = len(t.branches) - 1
			}
			g = len(t.of)
			t.of, t.first, t.reply = append(t.of, b), append(t.first, 0), append(t.reply, l.Type == "assistant")
		}
		for _, k := range keys {
			t.group[k] = g
		}
	}
	t.group["u:"+l.UUID] = g
	if l.Sidechain {
		return
	}
	t.last = g
	if l.Type != "attachment" { // 붙임의 시각은 실제로 적힌 때와 다를 수 있다
		at := l.Timestamp
		if n := len(t.spots); n > 0 && t.spots[n-1].at.After(at) {
			at = t.spots[n-1].at
		}
		t.spots = append(t.spots, spot{at, t.of[g], line, g})
	}
}

// visible 은 가지 b 의 에이전트가 가지 a 의 줄(line 번째, 묶음 group)을 물려받았는가다. 앞뒤는 보지 않는다.
func (r *Record) visible(a, line, group, b int) bool {
	for limit, from := math.MaxInt, -1; ; {
		if a == b {
			return line < limit || group == from
		}
		if b == 0 {
			return false
		}
		limit, from, b = r.branches[b].hide, r.branches[b].from, r.branches[b].parent
	}
}

// Shares 는 토막 a 가 토막 b 와 한 줄기에 있는가다. 거짓이면 b 의 에이전트는 a 를 보지 못했다.
func (r *Record) Shares(a, b Entry) bool { return r.visible(a.Branch, a.line, a.group, b.Branch) }

// SharesTime 은 그 시각에 세션에 들어간 것(훅이 넣은 글)이 토막 b 의 줄기에 있는가다. 그 시각까지 적힌 마지막 줄의 가지로 본다.
func (r *Record) SharesTime(at time.Time, b Entry) bool {
	i := sort.Search(len(r.spots), func(i int) bool { return r.spots[i].at.After(at) }) - 1
	return i < 0 || r.visible(r.spots[i].branch, r.spots[i].line, r.spots[i].group, b.Branch)
}

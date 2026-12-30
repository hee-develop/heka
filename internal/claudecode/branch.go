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
// 도구가 도는 동안 끼어든 에이전트의 글도 호출 옆에 매달린다. 되감기는 사용자의 말 앞에서만 일어나므로, 에이전트의 메시지에서 갈라진 것은 두 쪽이 모두 사용자의 말일 때만 되감기다.
// 압축한 자리는 부모가 없는 대신 logicalParentUuid 로 앞을 가리킨다.

// branch 는 갈라져 나온 가지다. hide 는 부모 가지에서 이 가지가 보지 못하는 첫 줄의 번호이고, from 은 갈라진 묶음이다. from 의 줄은 hide 뒤에 적혔어도 본 것이다.
type branch struct{ parent, hide, from int }

// spot 은 한 줄의 자리다. at 은 거기까지 읽은 줄의 가장 늦은 시각이다.
type spot struct {
	at                  time.Time
	branch, line, group int
	kind                int // 훅의 자리를 찾을 때 본다
}

const (
	spotOther   = iota
	spotPrompt  // 사용자의 말
	spotCompact // 압축한 자리
)

type linkLine struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype"`
	UUID      string          `json:"uuid"`
	Parent    json.RawMessage `json:"parentUuid"`
	Logical   string          `json:"logicalParentUuid"`
	Sidechain bool            `json:"isSidechain"`
	Meta      bool            `json:"isMeta"`
	Timestamp time.Time       `json:"timestamp"`
}

// said 는 사용자의 말인가. result 는 도구 결과의 줄인가다.
func (l linkLine) said(result bool) bool { return l.Type == "user" && !l.Meta && !result }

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
	said := l.said(len(keys) > 0)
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
		} else if parent == "" && said {
			up = 0 // 부모가 없는 사용자의 말은 처음으로 되감은 것이다. 안내와 붙임은 부모가 없어도 앞 줄에 잇는다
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
			case t.reply[up] && l.Type == "assistant":
			case t.first[up] == 0:
				t.first[up] = line
			default:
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
		kind := spotOther
		if said {
			kind = spotPrompt
		} else if l.Subtype == "compact_boundary" {
			kind = spotCompact
		}
		t.spots = append(t.spots, spot{at, t.of[g], line, g, kind})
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

// 훅은 시작한 때를 원장에 적는다. 프롬프트의 줄은 대개 그보다 0.1초 안쪽으로 먼저 적히지만 1초 안에서 늦기도 하고,
// 압축한 자리의 줄은 다시 시작하는 훅보다 늦게 적히는 일이 더 많다(10초까지 봤다).
const (
	promptGap  = time.Second
	compactGap = 10 * time.Second
)

// SharesHook 은 그 시각에 훅이 넣은 글이 토막 b 의 줄기에 있는가다. event 는 훅의 이름이고, 조회 결과처럼 훅이 아니면 빈 값이다.
// 프롬프트의 훅은 그 프롬프트의 줄, 압축 뒤의 SessionStart 는 압축한 자리의 줄에 붙는다. 그 밖에는 그 시각까지 적힌 마지막 줄에 붙은 것으로 본다.
func (r *Record) SharesHook(event string, at time.Time, b Entry) bool {
	next := sort.Search(len(r.spots), func(i int) bool { return r.spots[i].at.After(at) })
	i := next - 1
	switch event {
	case "UserPromptSubmit":
		i = r.near(at, next, spotPrompt, promptGap)
	case "SessionStart":
		i = r.near(at, next, spotCompact, compactGap)
	}
	return i < 0 || r.visible(r.spots[i].branch, r.spots[i].line, r.spots[i].group, b.Branch)
}

// near 는 at 에서 gap 안에 있는 kind 의 줄이다. 앞의 것을 먼저 보고, 없으면 마지막 줄이다. next 는 at 보다 늦은 첫 줄이다.
func (r *Record) near(at time.Time, next, kind int, gap time.Duration) int {
	for i := next - 1; i >= 0 && at.Sub(r.spots[i].at) <= gap; i-- {
		if r.spots[i].kind == kind {
			return i
		}
	}
	for i := next; i < len(r.spots) && r.spots[i].at.Sub(at) <= gap; i++ {
		if r.spots[i].kind == kind {
			return i
		}
	}
	return next - 1
}

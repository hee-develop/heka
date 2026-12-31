package audit

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/index"
	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/ledger"
	"github.com/hee-develop/heka/internal/lookup"
)

// removedTop 은 낱말 점수로만 잡힌 지워진 후보의 상한이다. 전달된 것과 주제어가 맞은 것은 이 수와 따로 든다(잠정). 지금 있는 항목의 기본 후보 수(session_judge.candidates)와 같다.
const removedTop = 20

// laterTop 은 낱말 점수로만 잡힌, 행동 뒤에 등록된 후보의 상한이다(잠정). 어느 것이 뽑혀도 갈래가 "미등록"이라 많이 볼 까닭이 적다.
const laterTop = 5

// relation 은 지워진 항목 대신 남은 항목이다.
// merged 는 내용이 거기 합쳐졌다는 뜻이다. 아니면 대체된 것이라 내용이 반대일 수도 있다.
type relation struct {
	into   string
	merged bool
}

// lifeOf 는 원장의 줄이 등록한 항목과 지운 항목이다. 해당하지 않으면 빈 값이다.
// 등록은 주입되고 조회될 수 있게 된 때다. 대기함에 오른 줄(add pending)은 등록이 아니고, 받아들인 줄(pending keep, replace)이 등록이다.
// 대기함은 이제 없지만 옛 줄이 남아 있다. replace 는 옛 항목을 은퇴 줄 없이 지웠고, fix 와 같은 id 로 바꾼 replace 는 있던 항목의 글만 고쳤다.
func lifeOf(r ledger.Row) (born, died string) {
	id := func(i int) string {
		if i < len(r.Injected) {
			return r.Injected[i].ID
		}
		return ""
	}
	switch r.Event + " " + r.Moment {
	case "add added", "pending keep":
		return id(0), ""
	case "pending replace":
		if id(0) != id(1) {
			return id(0), id(1)
		}
	}
	if r.Event == "retire" {
		return "", id(0)
	}
	return "", ""
}

// relations 는 검토와 대기함의 결정에서 지워진 id 와 남은 id 를 읽는다. 여러 번 지웠으면 마지막 것이다.
func relations(rows []ledger.Row) map[string]relation {
	out := map[string]relation{}
	for _, r := range rows {
		switch {
		case r.Event == "retire" && len(r.Injected) == 1:
			delete(out, r.Injected[0].ID) // 검토의 줄은 지운 줄 바로 뒤에 온다
		case r.Event == "pending" && r.Moment == "replace" && len(r.Injected) == 2 && r.Injected[0].ID != r.Injected[1].ID:
			out[r.Injected[1].ID] = relation{r.Injected[0].ID, false}
		case r.Event == "review" && len(r.Injected) == 2:
			added, target := r.Injected[0].ID, r.Injected[1].ID
			switch r.Moment {
			case "merge":
				out[added] = relation{target, true}
			case "drop-new":
				out[added] = relation{target, false}
			case "drop-old":
				out[target] = relation{added, false}
			}
		}
	}
	return out
}

func present(home, id string) bool {
	_, err := os.Stat(filepath.Join(home, "items", id+".md"))
	return err == nil
}

// Merged 는 지금 없는 항목마다 그 내용이 끝내 합쳐진 항목의 id 다. 합쳐진 항목이 다시 합쳐졌으면 따라간다.
func Merged(home string, rows []ledger.Row) map[string]string {
	rel, out := relations(rows), map[string]string{}
	for id := range rel {
		last := id
		for range rel { // 서로를 가리켜도 끝난다
			if r := rel[last]; !r.merged || present(home, last) {
				break
			}
			last = rel[last].into
		}
		if last != id {
			out[id] = last
		}
	}
	return out
}

// lifeEvent 는 항목이 생기거나 지워진 때다. exact 는 원장의 줄이 말하는 시각이다. 커밋은 등록보다 늦을 수 있다.
type lifeEvent struct {
	at          time.Time
	born, exact bool
}

// lives 는 이력과 원장에서 항목마다 생기고 지워진 때를 시각 순서로 모은다.
func lives(cs []change, rows []ledger.Row) map[string][]lifeEvent {
	out := map[string][]lifeEvent{}
	for _, c := range cs {
		if c.added || c.blob == "" {
			out[c.id] = append(out[c.id], lifeEvent{c.at, c.added, false})
		}
	}
	for _, row := range rows {
		born, died := lifeOf(row)
		if born != "" {
			out[born] = append(out[born], lifeEvent{parseTS(row.TS), true, true})
		}
		if died != "" {
			out[died] = append(out[died], lifeEvent{parseTS(row.TS), false, true})
		}
	}
	for _, l := range out {
		slices.SortStableFunc(l, func(a, b lifeEvent) int { return a.at.Compare(b.at) })
	}
	return out
}

// gap 은 지웠다가 다시 등록할 때까지 항목이 없던 동안이다.
type gap struct{ from, to time.Time }

// gaps 는 다시 등록한 때를 원장이 말하는 빈 기간만 돌려준다. 커밋만 있으면 언제 돌아왔는지 모른다.
// 1분 안에 다시 등록한 것은 항목을 고친 것이라 빈 기간으로 보지 않는다.
func gaps(life []lifeEvent) (out []gap) {
	var dead time.Time
	for _, e := range life {
		switch {
		case !e.born && dead.IsZero():
			dead = e.at
		case e.born && e.exact && !dead.IsZero():
			if e.at.Sub(dead) >= time.Minute {
				out = append(out, gap{dead, e.at})
			}
			dead = time.Time{}
		case e.born && !e.exact:
			dead = time.Time{}
		}
	}
	return out
}

// version 은 이력에 담긴 항목의 글 하나다.
type version struct {
	at time.Time
	it *item.Item
}

// removed 는 지금 없는 항목이다.
type removed struct {
	life     []lifeEvent // 시각 순서
	versions []version   // 시각 순서
	rel      relation
}

// existed 는 t 에 있었는가다. 그 뒤에 생긴 기록이 커밋뿐이거나 첫 기록이 지운 것이면 그때 이미 있었는지 알 수 없어 known 이 거짓이다.
func (r *removed) existed(t time.Time) (yes, known bool) {
	i := 0
	for ; i < len(r.life) && r.life[i].at.Before(t); i++ {
		yes = r.life[i].born
	}
	if yes || i == len(r.life) || !r.life[i].born {
		return yes, yes || i > 0
	}
	for ; i < len(r.life) && r.life[i].born; i++ {
		if r.life[i].exact {
			return false, true
		}
	}
	return false, false
}

// end 는 마지막으로 지워진 시각이다. 원장의 줄과 커밋이 함께 있으면 앞의 것이다.
func (r *removed) end() (at time.Time) {
	for _, e := range r.life {
		if e.born {
			at = time.Time{}
		} else if at.IsZero() {
			at = e.at
		}
	}
	return at
}

// text 는 t 때의 글이다. 그 앞의 커밋이 없으면 처음 담긴 글이다.
func (r *removed) text(t time.Time) *item.Item {
	it := r.versions[0].it
	for _, v := range r.versions {
		if v.at.After(t) {
			break
		}
		it = v.it
	}
	return it
}

// note 는 입력에 적는 지워진 시각과 남은 항목이다.
func (r *removed) note() string {
	s := "  지워짐: " + clock(r.end())
	switch {
	case r.rel.into == "":
	case r.rel.merged:
		s += " (" + r.rel.into + " 에 합쳐짐)"
	default:
		s += " (" + r.rel.into + " 로 대체됨)"
	}
	return s + "\n"
}

// change 는 이력에서 항목 파일 하나가 바뀐 것이다. blob 은 바뀐 뒤의 내용이고, 지웠으면 비어 있다.
type change struct {
	id, blob string
	at       time.Time
	added    bool
}

func gitOut(ctx context.Context, home string, stdin io.Reader, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, "git", append([]string{"-C", home}, args...)...)
	c.Stdin = stdin
	return c.Output()
}

// history 는 items/ 바로 아래 항목 파일의 이력을 오래된 것부터 한 번에 읽는다.
// 커밋 시각은 초로 잘려 있어 그 초의 끝으로 본다. 원장의 줄은 커밋보다 먼저 쓰는데, 그대로 견주면 같은 초의 커밋이 앞서 보인다.
func history(ctx context.Context, home string) ([]change, error) {
	out, err := gitOut(ctx, home, nil, "log", "--reverse", "--no-renames", "--diff-filter=AMD", "--relative", "--raw", "--no-abbrev", "--format=%x00%cI", "--", "items")
	if err != nil {
		return nil, err
	}
	var cs []change
	var at time.Time
	for _, l := range strings.Split(string(out), "\n") {
		if ts, ok := strings.CutPrefix(l, "\x00"); ok {
			at = parseTS(ts).Add(time.Second - 1)
			continue
		}
		meta, name, ok := strings.Cut(l, "\t")
		f := strings.Fields(meta) // :옛모드 새모드 옛blob 새blob 상태
		id, md := strings.CutSuffix(path.Base(name), ".md")
		if !ok || !md || len(f) != 5 || path.Dir(name) != "items" || at.IsZero() {
			continue
		}
		c := change{id: id, at: at, added: f[4] == "A"}
		if f[4] != "D" {
			c.blob = f[3]
		}
		cs = append(cs, c)
	}
	return cs, nil
}

// blobs 는 내용들을 git 한 번으로 읽는다.
func blobs(ctx context.Context, home string, ids []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if len(ids) == 0 {
		return out, nil
	}
	raw, err := gitOut(ctx, home, strings.NewReader(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(bytes.NewReader(raw))
	for {
		head, err := r.ReadString('\n')
		if err != nil {
			return out, nil
		}
		var id, kind string
		var n int
		if _, err := fmt.Sscan(head, &id, &kind, &n); err != nil {
			continue // 없는 내용이다("<id> missing")
		}
		b := make([]byte, n+1) // 내용 뒤에 줄바꿈이 하나 붙는다
		if _, err := io.ReadFull(r, b); err != nil {
			return out, nil
		}
		out[id] = b[:n]
	}
}

// exhume 는 이력에는 있고 지금은 없는 항목을 되살린다. lost 는 지워졌는데 글을 찾거나 읽을 수 없어 되살리지 못한 수다.
func exhume(ctx context.Context, home string, cs []change, rows []ledger.Row, life map[string][]lifeEvent) (gone map[string]*removed, lost int, err error) {
	out, rel := map[string]*removed{}, relations(rows)
	for id := range life {
		if !present(home, id) {
			out[id] = &removed{life: life[id], rel: rel[id]}
		}
	}
	var want []string
	for _, c := range cs {
		if out[c.id] != nil && c.blob != "" {
			want = append(want, c.blob)
		}
	}
	text, err := blobs(ctx, home, want)
	if err != nil {
		return nil, 0, err
	}
	for _, c := range cs {
		if r, b := out[c.id], text[c.blob]; r != nil && b != nil {
			if it := item.ParseBytes(filepath.Join(home, "items", c.id+".md"), b); it.Valid() {
				r.versions = append(r.versions, version{c.at, it})
			}
		}
	}
	for id, r := range out {
		if len(r.versions) == 0 {
			delete(out, id)
			lost++
			continue
		}
		slices.SortStableFunc(r.versions, func(a, b version) int { return a.at.Compare(b.at) })
	}
	return out, lost, nil
}

// removedIndex 는 지워진 항목만의 색인이다. 임시 폴더에 두고, 지금 항목과 같은 방법으로 찾는다.
type removedIndex struct {
	dir string
	ix  *index.Index
}

func newRemovedIndex(cfg *config.Config, gone map[string]*removed) (*removedIndex, error) {
	if len(gone) == 0 {
		return nil, nil
	}
	dir, err := os.MkdirTemp("", "heka-removed-")
	if err != nil {
		return nil, err
	}
	x := &removedIndex{dir: dir}
	var items []*item.Item
	for _, r := range gone {
		items = append(items, r.versions[len(r.versions)-1].it)
	}
	slices.SortFunc(items, func(a, b *item.Item) int { return strings.Compare(a.ID, b.ID) })
	if _, err = index.Build(dir, items, cfg, "removed"); err == nil {
		x.ix, err = index.Open(dir)
	}
	if err != nil {
		x.close()
		return nil, err
	}
	return x, nil
}

func (x *removedIndex) close() {
	if x == nil {
		return
	}
	if x.ix != nil {
		x.ix.Close()
	}
	_ = os.RemoveAll(x.dir)
}

// find 는 물음에 맞고 그때 없던 것이 아닌 지워진 항목이다. 낱말 점수로만 잡힌 것은 그때 있던 것이 확실한 항목을 먼저 두고 고른다.
// 전달된 것(delivered)은 부르는 쪽이 모두 넣으므로 자리를 쓰지 않게 뺀다.
// 주제어가 맞은 것(about)과 낱말 점수로 고른 것(words)을 나눠 돌려준다.
func (x *removedIndex) find(cfg *config.Config, q lookup.Query, existed func(id string) (yes, known bool), delivered, fits func(id string) bool) (about, words, cut []string, err error) {
	if x == nil {
		return nil, nil, nil, nil
	}
	about, words, err = matches(x.ix, cfg, q)
	if err != nil {
		return nil, nil, nil, err
	}
	drop := func(id string) bool { yes, known := existed(id); return known && !yes || delivered(id) }
	about, words = slices.DeleteFunc(about, drop), slices.DeleteFunc(words, drop)
	slices.SortStableFunc(words, func(a, b string) int {
		_, ka := existed(a)
		_, kb := existed(b)
		switch {
		case ka == kb:
			return 0
		case ka:
			return -1
		}
		return 1
	})
	words, cut = top(words, removedTop, fits)
	return about, words, cut, nil
}

// matches 는 물음에 맞는 항목을 주제어가 맞은 것과 낱말 점수로만 잡힌 것(점수가 높은 순서)으로 나눠 모두 돌려준다.
func matches(ix *index.Index, cfg *config.Config, q lookup.Query) (about, words []string, err error) {
	terms, err := ix.AboutMatches(q.Text)
	if err != nil {
		return nil, nil, err
	}
	q.Limit = math.MaxInt32
	res, err := lookup.Find(ix, cfg, q)
	if err != nil {
		return nil, nil, err
	}
	for _, h := range res.Items {
		if slices.ContainsFunc(terms, func(m index.AboutMatch) bool { return m.ID == h.ID }) {
			about = append(about, h.ID)
		} else {
			words = append(words, h.ID)
		}
	}
	return about, words, nil
}

// top 은 조건이 맞는 것을 앞에서부터 n 개 고른다. 조건이 맞지 않는 것은 자리를 쓰지 않고, 자리가 차기 전에 나온 것만 함께 돌려주어 뺀 수를 세게 한다.
// cut 은 조건이 맞는데 자리가 없어 빠진 것이다.
func top(ids []string, n int, fits func(id string) bool) (kept, cut []string) {
	for _, id := range ids {
		switch ok := fits(id); {
		case n > 0:
			kept = append(kept, id)
			if ok {
				n--
			}
		case ok:
			cut = append(cut, id)
		}
	}
	return kept, cut
}

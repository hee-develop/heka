package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/action"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/index"
	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/judge"
	"github.com/hee-develop/heka/internal/ledger"
	"github.com/hee-develop/heka/internal/lookup"
	"github.com/hee-develop/heka/internal/session"
)

// LoadItems 는 지금 있는 항목을 id 로 모은다.
func LoadItems(home string, cfg *config.Config) (map[string]*item.Item, error) {
	list, err := item.LoadDir(filepath.Join(home, "items"), action.Vocab(cfg))
	if err != nil {
		return nil, err
	}
	m := map[string]*item.Item{}
	for _, it := range list {
		if it.Valid() {
			m[it.ID] = it
		}
	}
	return m, nil
}

// Judge 는 세션을 판정하는 데 쓰는 것이다.
type Judge struct {
	home  string
	cfg   *config.Config
	items map[string]*item.Item
	reg   registry
	ix    *index.Index
}

// NewJudge 는 색인을 준비한다. 색인이 낡았으면 다시 만든다.
func NewJudge(home string, cfg *config.Config, rows []ledger.Row) (*Judge, error) {
	items, err := LoadItems(home, cfg)
	if err != nil {
		return nil, err
	}
	if err := index.Ensure(home, cfg); err != nil {
		return nil, err
	}
	ix, err := index.Open(home)
	if err != nil {
		return nil, err
	}
	return &Judge{home, cfg, items, newRegistry(home, rows), ix}, nil
}

func (j *Judge) Close() { j.ix.Close() }

// EvidenceEvent 는 사람이 확인할 사건의 근거다. 원장에 없는 인용과 설명이 여기에만 있다.
type EvidenceEvent struct {
	ledger.JudgedEvent
	Quote       string `json:"quote"`
	QuoteFound  bool   `json:"quote_found"` // 인용이 그 토막에 글자 그대로 있는가
	Description string `json:"description"`
	FirstItem   string `json:"first_item"`
	Real        *bool  `json:"real,omitempty"`
	SecondItem  string `json:"second_item"`
	Reason      string `json:"reason"`
}

// Evidence 는 세션 하나의 근거 파일이다.
type Evidence struct {
	Session    string              `json:"session"`
	Version    int                 `json:"version"`
	Transcript string              `json:"transcript"`
	Failure    string              `json:"failure,omitempty"`
	Events     []EvidenceEvent     `json:"events"`
	Items      []ledger.JudgedItem `json:"items"`
}

// EvidencePath 는 근거 파일의 경로다. 판마다 따로 두고, 실패는 failed 하나에 덮어쓴다.
func EvidencePath(home, id, version string) string {
	name := strings.TrimSuffix(filepath.Base(session.Path(home, id)), ".json")
	return filepath.Join(home, "audits", "evidence", name+"."+version+".json")
}

// Run 은 세션 하나를 판정해 근거 파일과 원장에 쓴다. 판정에 실패하면 실패한 줄을 남기고 까닭을 돌려준다.
func (j *Judge) Run(ctx context.Context, s *Session, now time.Time) error {
	sj := &ledger.SessionJudge{Session: s.ID, Version: j.cfg.SessionJudge.Version, Start: formatTS(s.Start), End: formatTS(s.End),
		Events: []ledger.JudgedEvent{}, Items: []ledger.JudgedItem{}}
	ev := &Evidence{Session: s.ID, Version: sj.Version, Transcript: s.Path, Events: []EvidenceEvent{}, Items: sj.Items}
	start := time.Now()
	why, err := j.judge(ctx, s, sj, ev)
	sj.MS = time.Since(start).Milliseconds()
	version := "v" + strconv.Itoa(sj.Version)
	if err == nil {
		for _, e := range ev.Events {
			sj.Events = append(sj.Events, e.JudgedEvent)
		}
		ev.Items = sj.Items
		if werr := writeEvidence(EvidencePath(j.home, s.ID, version), ev); werr != nil {
			why, err = "write", werr
		}
	}
	if err != nil {
		// 반쯤 된 판정은 남기지 않는다. 다음 실행에서 처음부터 다시 한다.
		sj.Failed, sj.Events, sj.Items = why, []ledger.JudgedEvent{}, []ledger.JudgedItem{}
		ev.Failure = err.Error()
		_ = writeEvidence(EvidencePath(j.home, s.ID, "failed"), ev)
	} else {
		_ = os.Remove(EvidencePath(j.home, s.ID, "failed"))
	}
	if lerr := ledger.Append(j.home, ledger.Row{Event: ledger.SessionJudgeEvent, Moment: "judge-sessions", SessJudge: sj}, now); lerr != nil {
		return fmt.Errorf("원장 쓰기 실패: %w", lerr)
	}
	s.LastFailed = err != nil
	if err == nil {
		s.Judged, s.State = sj, StateDone
	} else if s.Judged == nil {
		s.State = StateFailed
	}
	return err
}

func writeEvidence(path string, ev *Evidence) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

func (j *Judge) ask(ctx context.Context, sj *ledger.SessionJudge, in string) (string, string, error) {
	sj.Calls++
	out, err := judge.RunCommand(ctx, j.cfg.SessionJudge.Command, j.cfg.SessionJudge.Timeout, in)
	switch {
	case judge.IsTimeout(err):
		return "", "timeout", err
	case err != nil:
		return "", "command", err
	}
	return out, "", nil
}

// judge 는 조각마다 1차로 묻고, 찾은 사건마다 2차로 묻는다. 돌려주는 글은 실패의 종류다.
func (j *Judge) judge(ctx context.Context, s *Session, sj *ledger.SessionJudge, ev *Evidence) (string, error) {
	c := j.cfg.SessionJudge
	entries := s.Rec.Entries
	chunks := split(entries, c.ChunkChars)
	type key struct{ uuid, kind, item string }
	done := map[key]bool{}
	answers := map[string][]string{} // 필수 항목 → 조각마다의 답
	for n, ch := range chunks {
		in, list := s.firstInput(c.Instruction, j.items, chunks, n, c.ChunkChars)
		out, why, err := j.ask(ctx, sj, in)
		if err != nil {
			return why, err
		}
		a, err := parseFirst(out)
		if err != nil {
			return "answer", err
		}
		given := map[string]string{}
		for _, it := range a.Items {
			if _, dup := given[it.ID]; !dup && slices.Contains([]string{ledger.VerdictKept, ledger.VerdictViolated, ledger.VerdictNA}, it.Verdict) {
				given[it.ID] = it.Verdict
			}
		}
		saw := map[string]bool{}
		for _, it := range list {
			saw[it.id] = true
			if it.must {
				v := given[it.id]
				if v == "" {
					v = ledger.VerdictUnanswered
				}
				answers[it.id] = append(answers[it.id], v)
			}
		}
		for _, fe := range *a.Events {
			at, _ := strconv.Atoi(strings.TrimPrefix(fe.Ref, "m"))
			at--
			if at >= 0 && at < ch.from {
				continue // 참고로 붙인 앞 조각의 것이다. 그 조각에서 이미 물었다
			}
			if !saw[fe.Item] {
				fe.Item = ""
			}
			e := EvidenceEvent{Quote: fe.Quote, Description: fe.Description, FirstItem: fe.Item}
			known := fe.Kind == ledger.KindUserCorrection || fe.Kind == ledger.KindRuleViolation
			if known {
				e.Kind = fe.Kind
			}
			if at < 0 || at > ch.to || !known {
				// 기록에 없는 자리나 모르는 종류다. 확인할 수 없으므로 갈래에 넣지 않는다.
				e.Bucket = ledger.BucketDisputed
				ev.Events = append(ev.Events, e)
				continue
			}
			k := key{entries[at].UUID, fe.Kind, fe.Item}
			if done[k] {
				continue
			}
			done[k] = true
			e.UUID, e.TS = entries[at].UUID, formatTS(entries[at].Time)
			e.QuoteFound = trimmed(fe.Quote) != "" && strings.Contains(entries[at].Text, trimmed(fe.Quote))
			if why, err := j.confirm(ctx, s, sj, fe, at, saw, &e); err != nil {
				return why, err
			}
			ev.Events = append(ev.Events, e)
		}
	}
	sj.Items = settle(answers, ev.Events)
	return "", nil
}

// confirm 은 사건 하나를 다시 물어 갈래를 정한다.
func (j *Judge) confirm(ctx context.Context, s *Session, sj *ledger.SessionJudge, fe firstEvent, at int, saw map[string]bool, e *EvidenceEvent) (string, error) {
	entry := s.Rec.Entries[at]
	res, err := lookup.Find(j.ix, j.cfg, lookup.Query{Text: fe.Description, Scopes: lookup.Scopes(j.cfg, nil, s.Rec.Cwd),
		Budget: math.MaxInt32, Today: day(entry.Time)})
	if err != nil {
		return "search", err
	}
	var cands []*item.Item
	add := func(id string) {
		if it := j.items[id]; it != nil && !slices.Contains(cands, it) {
			cands = append(cands, it)
		}
	}
	add(fe.Item)
	for _, h := range res.Items {
		add(h.ID)
	}
	out, why, err := j.ask(ctx, sj, confirmInput(j.cfg.SessionJudge.ConfirmInstruction, s.Rec.Entries, at, fe, cands))
	if err != nil {
		return why, err
	}
	a, err := parseConfirm(out)
	if err != nil {
		return "answer", err
	}
	e.Real, e.SecondItem, e.Reason = a.Real, a.Item, a.Reason
	offered := a.Item == "" || slices.ContainsFunc(cands, func(it *item.Item) bool { return it.ID == a.Item })
	// 1차는 전달된 항목만 보았다. 그래서 1차가 "없음"이라 하고 2차가 1차에 없던 항목을 고른 것은 갈린 것이 아니다.
	agree := a.Item == fe.Item || (fe.Item == "" && !saw[a.Item])
	if !*a.Real || !offered || !agree {
		e.Bucket = ledger.BucketDisputed
		return "", nil
	}
	e.Item = a.Item
	e.Bucket = bucket(a.Item, entry.Time, cutoff(s.Rec.Entries, at, fe.Kind), s.delivered, j.reg)
	return "", nil
}

// settle 은 조각마다의 답을 필수 항목별 판정 하나로 모으고 확인된 사건과 맞춘다.
// 어김은 두 번째 물음에서도 그 항목을 어긴 사건으로 확인됐을 때만이고, 한쪽만 어김이면 갈림이다.
func settle(answers map[string][]string, events []EvidenceEvent) []ledger.JudgedItem {
	confirmed := map[string]bool{}
	for _, e := range events {
		if e.Bucket == ledger.BucketDelivered {
			confirmed[e.Item] = true
		}
	}
	out := []ledger.JudgedItem{}
	for id, vs := range answers {
		v := ledger.VerdictNA
		for _, w := range []string{ledger.VerdictViolated, ledger.VerdictUnanswered, ledger.VerdictKept} {
			if slices.Contains(vs, w) {
				v = w
				break
			}
		}
		if confirmed[id] != (v == ledger.VerdictViolated) {
			v = ledger.VerdictSplit
		}
		out = append(out, ledger.JudgedItem{ID: id, Verdict: v})
	}
	slices.SortFunc(out, func(a, b ledger.JudgedItem) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Package audit 는 끝난 세션에서 반복 실수를 세는 측정이다(heka judge-sessions, heka incidents).
// 모델은 사건을 찾고 확인하기만 하고, 어느 갈래인지는 원장과 이력의 시각으로 코드가 정한다.
// 항목은 고치지 않는다. 쓰는 것은 원장과 audits/ 뿐이다.
package audit

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
	"github.com/hee-develop/heka/internal/session"
)

const tsLayout = "2006-01-02T15:04:05.000Z"

func formatTS(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(tsLayout)
}

func parseTS(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

// Range 는 날짜 범위다(UTC, 양끝 포함). 빈 값은 그쪽 끝이 열려 있다는 뜻이다.
type Range struct{ Since, Until string }

func (r Range) has(d string) bool {
	return (r.Since == "" || d >= r.Since) && (r.Until == "" || d <= r.Until)
}

// overlaps 는 [start, end] 의 활동이 범위와 겹치는가.
func (r Range) overlaps(start, end time.Time) bool {
	return (r.Since == "" || day(end) >= r.Since) && (r.Until == "" || day(start) <= r.Until)
}

// 세션이 판정을 기다리는 까닭이다. 빈 값은 지금 판으로 판정이 끝난 것이다.
const (
	StateDone     = ""
	StateNew      = "new"      // 판정한 적 없음
	StateFailed   = "failed"   // 성공한 판정이 없고 마지막 시도가 실패함
	StateGrown    = "grown"    // 판정 뒤에 기록이 늘어남
	StateOutdated = "outdated" // 옛 판으로만 판정됨
)

// Session 은 판정 대상인 본체 세션 하나다. Judged 는 세는 데 쓰는 판정(가장 최근 판의 마지막 성공)이다.
type Session struct {
	ID         string
	Path       string
	Start, End time.Time
	State      string
	Judged     *ledger.SessionJudge
	Rec        *claudecode.Record // 기록이 사라진 세션은 nil
	LastFailed bool               // 마지막 시도가 실패함
	delivered  map[string]time.Time
}

// Excluded 는 판정하지 않고 세기만 한 것이다.
type Excluded struct {
	Subagents    int `json:"subagents"`     // 서브에이전트
	OtherTools   int `json:"other_tools"`   // 다른 도구의 세션
	NoTranscript int `json:"no_transcript"` // 세션 기록 파일이 없음
	Shadow       int `json:"shadow"`        // 그림자 방식의 줄만 있음(전달한 것이 없다)
	Empty        int `json:"empty"`         // 에이전트의 응답이 없음
	Active       int `json:"active"`        // 아직 끝난 것으로 보지 않음
}

// Scanned 는 원장과 세션 기록을 훑은 결과다.
type Scanned struct {
	Range    Range
	Sessions []*Session // 끝난 시각 순서
	Excluded Excluded
}

// latest 는 세션마다 셀 판정과, 마지막 시도가 실패했는지를 고른다.
// 여러 판이 있으면 가장 높은 판, 같은 판이면 나중 것이다.
func latest(rows []ledger.Row) (ok map[string]*ledger.SessionJudge, failed map[string]bool) {
	ok, failed = map[string]*ledger.SessionJudge{}, map[string]bool{}
	for _, r := range rows {
		j := r.SessJudge
		if r.Event != ledger.SessionJudgeEvent || j == nil || j.Agent != "" {
			continue
		}
		failed[j.Session] = j.Failed != ""
		if j.Failed == "" && (ok[j.Session] == nil || j.Version >= ok[j.Session].Version) {
			ok[j.Session] = j
		}
	}
	return ok, failed
}

// Scan 은 원장에 줄이 있는 세션을 모아 판정 대상과 제외한 수를 가른다. 읽기만 한다.
func Scan(home string, cfg *config.Config, rows []ledger.Row, rg Range, now time.Time) Scanned {
	type seen struct {
		first, last time.Time
		live        bool // 그림자가 아닌 줄이 있음
		agents      map[string]time.Time
		delivered   map[string]time.Time
	}
	all := map[string]*seen{}
	var order []string
	for _, r := range rows {
		if !r.IsHook() || r.Session == "" {
			continue
		}
		s := all[r.Session]
		ts := parseTS(r.TS)
		if s == nil {
			s = &seen{first: ts, agents: map[string]time.Time{}, delivered: map[string]time.Time{}}
			all[r.Session] = s
			order = append(order, r.Session)
		}
		if ts.After(s.last) {
			s.last = ts
		}
		if r.Shadow {
			continue
		}
		s.live = true
		if r.Agent != "" {
			s.agents[r.Agent] = ts
			continue
		}
		for _, i := range r.Injected {
			deliver(s.delivered, i.ID, ts)
		}
	}
	good, failed := latest(rows)
	out := Scanned{Range: rg}
	for _, id := range order {
		s := all[id]
		path := session.Load(home, id).Transcript
		other := path != "" && !claudecode.IsMainTranscript(path, id)
		inRange := rg.overlaps(s.first, s.last)
		if !other && s.live {
			for _, t := range s.agents {
				if rg.has(day(t)) {
					out.Excluded.Subagents++
				}
			}
		}
		if other || !s.live {
			if inRange && other {
				out.Excluded.OtherTools++
			} else if inRange {
				out.Excluded.Shadow++
			}
			continue
		}
		var rec *claudecode.Record
		if st, err := os.Stat(path); path != "" && err == nil {
			if rg.Since != "" && day(st.ModTime()) < rg.Since {
				continue // 기록의 마지막 활동은 고친 시각보다 늦을 수 없다
			}
			rec, _ = claudecode.ReadRecord(path, cfg.ClaudeCode.ToolPromptPrefixes)
		}
		ses := &Session{ID: id, Path: path, Judged: good[id], Rec: rec, LastFailed: failed[id], delivered: s.delivered}
		if rec == nil {
			if ses.Judged == nil {
				if inRange {
					out.Excluded.NoTranscript++
				}
				continue
			}
			// 판정한 뒤에 기록이 지워졌다. 다시 판정할 수는 없지만 판정은 센다.
			ses.Start, ses.End = parseTS(ses.Judged.Start), parseTS(ses.Judged.End)
			if rg.overlaps(ses.Start, ses.End) {
				out.Sessions = append(out.Sessions, ses)
			}
			continue
		}
		if !slices.ContainsFunc(rec.Entries, func(e claudecode.Entry) bool { return e.Kind != claudecode.EntryUser }) {
			if inRange {
				out.Excluded.Empty++
			}
			continue
		}
		ses.Start, ses.End = rec.Entries[0].Time, rec.Entries[0].Time
		for _, e := range rec.Entries {
			if e.Time.After(ses.End) {
				ses.End = e.Time
			}
			if e.Time.Before(ses.Start) {
				ses.Start = e.Time
			}
		}
		if !rg.overlaps(ses.Start, ses.End) {
			continue
		}
		if now.Sub(ses.End) < cfg.SessionJudge.Settle && ses.Judged == nil {
			out.Excluded.Active++
			continue
		}
		for _, f := range rec.Found {
			deliver(ses.delivered, f.ID, f.Time)
		}
		switch j := ses.Judged; {
		case j == nil && ses.LastFailed:
			ses.State = StateFailed
		case j == nil:
			ses.State = StateNew
		case now.Sub(ses.End) < cfg.SessionJudge.Settle:
			ses.State = StateDone // 다시 이어진 세션이다. 끝날 때까지 앞의 판정을 쓴다
		case formatTS(ses.End) > j.End:
			ses.State = StateGrown
		case j.Version < cfg.SessionJudge.Version:
			ses.State = StateOutdated
		}
		out.Sessions = append(out.Sessions, ses)
	}
	slices.SortStableFunc(out.Sessions, func(a, b *Session) int { return a.End.Compare(b.End) })
	return out
}

// deliver 는 항목이 처음 전달된 시각을 적는다.
func deliver(m map[string]time.Time, id string, t time.Time) {
	if old, ok := m[id]; !ok || t.Before(old) {
		m[id] = t
	}
}

// Pending 은 이번에 판정할 세션을 순서대로 고른다. 처음인 것과 늘어난 것이 먼저이고 실패했던 것은 뒤다.
// 늘 실패하는 세션이 상한을 다 차지하지 않게 하려는 것이다.
// 옛 판으로 판정된 세션은 rejudge 일 때만 든다. held 는 그래서 빠진 수다.
func (s Scanned) Pending(rejudge bool) (todo []*Session, held int) {
	var retry []*Session
	for _, x := range s.Sessions {
		switch {
		case x.Rec == nil || x.State == StateDone:
		case x.State == StateOutdated && !rejudge:
			held++
		case x.LastFailed:
			retry = append(retry, x)
		default:
			todo = append(todo, x)
		}
	}
	return append(todo, retry...), held
}

func (e Excluded) text() string {
	return fmt.Sprintf("서브에이전트 %d, 다른 도구 %d, 기록 없음 %d, 그림자 %d, 응답 없음 %d, 아직 진행 중 %d",
		e.Subagents, e.OtherTools, e.NoTranscript, e.Shadow, e.Empty, e.Active)
}

func trimmed(s string) string { return strings.TrimSpace(s) }

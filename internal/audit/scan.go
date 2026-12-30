// Package audit 는 끝난 세션에서 반복 실수를 세는 측정이다(heka judge-sessions, heka incidents).
// 모델은 사건을 찾고 확인하기만 하고, 어느 갈래인지는 원장과 이력의 시각으로 코드가 정한다.
// 항목은 고치지 않는다. 쓰는 것은 원장과 audits/ 뿐이다.
package audit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/judge"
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

// Range 는 날짜 범위다(양끝 포함). 빈 값은 그쪽 끝이 열려 있다는 뜻이다. 날짜는 Loc 의 것이고, Loc 이 없으면 이 기계의 현지 시각이다.
type Range struct {
	Since, Until string
	Loc          *time.Location
}

func (r Range) loc() *time.Location {
	if r.Loc == nil {
		return time.Local
	}
	return r.Loc
}

func (r Range) day(t time.Time) string { return t.In(r.loc()).Format(time.DateOnly) }

func (r Range) has(d string) bool {
	return (r.Since == "" || d >= r.Since) && (r.Until == "" || d <= r.Until)
}

// any 는 활동한 날 가운데 범위에 드는 날이 있는가.
func (r Range) any(days map[string]bool) bool {
	for d := range days {
		if r.has(d) {
			return true
		}
	}
	return false
}

// 세션이 판정을 기다리는 까닭이다. 빈 값은 지금 판으로 판정이 끝난 것이다.
const (
	StateDone       = ""
	StateNew        = "new"        // 판정한 적 없음
	StateFailed     = "failed"     // 성공한 판정이 없고 마지막 시도가 실패함
	StateGrown      = "grown"      // 판정 뒤에 기록이 늘어남
	StateOutdated   = "outdated"   // 옛 판으로만 판정됨
	StateUnreadable = "unreadable" // 말을 주고받은 세션인데 기록을 읽지 못함
)

// Session 은 판정 대상인 본체 세션 하나다. Judged 는 세는 데 쓰는 판정(가장 최근 판의 마지막 성공)이다.
type Session struct {
	ID         string
	Path       string
	Start, End time.Time
	State      string
	Judged     *ledger.SessionJudge
	JudgedAt   time.Time
	Rec        *claudecode.Record   // 읽지 못한 세션은 nil
	Failure    *ledger.SessionJudge // 마지막 시도가 실패했고 아직 판정을 기다리면 그 기록
	Noted      bool                 // 읽기 실패를 이미 원장에 남겼음
	Active     bool                 // 판정한 뒤 다시 이어져 아직 끝나지 않음
	Prompts    int                  // 원장에 남은 본체 프롬프트의 수
	days       map[string]bool      // 활동한 날
	delivered  map[string][]delivery
}

// Excluded 는 판정하지 않고 세기만 한 것이다.
type Excluded struct {
	Subagents  int `json:"subagents"`   // 서브에이전트
	OtherTools int `json:"other_tools"` // 다른 도구의 세션
	NoPath     int `json:"no_path"`     // 세션 기록의 경로를 모름
	NoTalk     int `json:"no_talk"`     // 열기만 하고 말을 주고받지 않음
	Shadow     int `json:"shadow"`      // 그림자 방식의 줄만 있음(전달한 것이 없다)
	JudgeRuns  int `json:"judge_runs"`  // 판정 명령이 띄운 세션
	Automated  int `json:"automated"`   // 기록을 저장하지 않은 자동 실행. 사람이 친 말이 없다
	Empty      int `json:"empty"`       // 에이전트의 응답이 없음
	Active     int `json:"active"`      // 아직 끝난 것으로 보지 않음
}

// Scanned 는 원장과 세션 기록을 훑은 결과다.
type Scanned struct {
	Range    Range
	Sessions []*Session // 끝난 시각 순서
	Excluded Excluded
}

// attempt 는 원장에 남은 세션 판정 하나다.
type attempt struct {
	*ledger.SessionJudge
	at time.Time
}

// latest 는 세션마다 셀 판정과, 마지막 시도를 고른다.
// 여러 판이 있으면 가장 높은 판, 같은 판이면 나중 것이다.
func latest(rows []ledger.Row) (ok, last map[string]attempt) {
	ok, last = map[string]attempt{}, map[string]attempt{}
	for _, r := range rows {
		j := r.SessJudge
		if r.Event != ledger.SessionJudgeEvent || j == nil || j.Agent != "" {
			continue
		}
		a := attempt{j, parseTS(r.TS)}
		last[j.Session] = a
		if old, dup := ok[j.Session]; j.Failed == "" && (!dup || j.Version >= old.Version) {
			ok[j.Session] = a
		}
	}
	return ok, last
}

// transcript 는 세션 기록의 경로를 찾는다. 적힌 자리에 없으면 옆 폴더에서 같은 이름을 찾는다.
// 작업 폴더를 옮긴 세션은 기록이 다른 프로젝트 폴더로 옮겨 간다.
func transcript(path string) (string, os.FileInfo, error) {
	st, err := os.Stat(path)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return path, st, err
	}
	near, _ := filepath.Glob(filepath.Join(filepath.Dir(filepath.Dir(path)), "*", filepath.Base(path)))
	for _, p := range near {
		if st, e := os.Stat(p); e == nil {
			return p, st, nil
		}
	}
	return path, nil, err
}

// Scan 은 원장에 줄이 있는 세션을 모아 판정 대상과 제외한 수를 가른다. 읽기만 한다.
func Scan(home string, cfg *config.Config, rows []ledger.Row, rg Range, now time.Time) Scanned {
	type seen struct {
		first, last time.Time
		live        bool // 그림자가 아닌 줄이 있음
		spoke       bool // 본체가 말을 받았거나 일한 줄이 있음
		acted       bool // 에이전트 쪽의 줄(도구 호출, 턴 종료)이 있음
		prompts     int  // 본체가 받은 프롬프트
		made        int  // 그중 도구가 만들어 넣은 것
		days        map[string]bool
		agents      map[string]time.Time
		delivered   map[string][]delivery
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
			s = &seen{first: ts, days: map[string]bool{}, agents: map[string]time.Time{}, delivered: map[string][]delivery{}}
			all[r.Session] = s
			order = append(order, r.Session)
		}
		if ts.After(s.last) {
			s.last = ts
		}
		s.days[rg.day(ts)] = true
		if r.Shadow {
			continue
		}
		s.live = true
		if r.Agent != "" {
			s.agents[r.Agent] = ts
			continue
		}
		s.spoke = s.spoke || r.Event == "UserPromptSubmit" || r.Event == "PreToolUse" || r.Event == "Stop"
		s.acted = s.acted || r.Event == "PreToolUse" || r.Event == "Stop"
		if r.Event == "UserPromptSubmit" {
			s.prompts++
			if r.ToolMade {
				s.made++
			}
		}
		for _, i := range r.Injected {
			s.delivered[i.ID] = append(s.delivered[i.ID], delivery{at: ts, hash: i.Hash, event: r.Event})
		}
	}
	good, last := latest(rows)
	out := Scanned{Range: rg}
	settle := cfg.SessionJudge.Settle
	histories := map[string]*claudecode.History{}
	automated := func(id, path string, s *seen) bool {
		if s.prompts > 0 && s.made == s.prompts {
			return true
		}
		if s.prompts != 1 {
			return false // 여러 번 주고받았으면 이력에 없어도 대화일 수 있다. 편집기에서 연 세션은 이력을 남기지 않는다
		}
		p := claudecode.HistoryPath(path)
		if histories[p] == nil {
			histories[p] = claudecode.ReadHistory(p)
		}
		return histories[p].Lacks(id, s.first)
	}
	var read []*Session // 읽은 본체 기록 모두. 범위 밖의 것도 든다
	for _, id := range order {
		s := all[id]
		state := session.Load(home, id)
		path := state.Transcript
		inRange := rg.any(s.days)
		count := func(n *int) {
			if inRange {
				*n++
			}
		}
		if path != "" && !claudecode.IsMainTranscript(path, id) {
			count(&out.Excluded.OtherTools)
			continue
		}
		if !s.live {
			count(&out.Excluded.Shadow)
			continue
		}
		if judge.IsIsolated(state.Cwd) || judge.IsIsolatedTranscript(path) {
			count(&out.Excluded.JudgeRuns)
			continue
		}
		agents := 0
		for _, t := range s.agents {
			if rg.has(rg.day(t)) {
				agents++
			}
		}
		ses := &Session{ID: id, Path: path, Prompts: s.prompts, days: s.days, delivered: s.delivered, Start: s.first, End: s.last}
		if a, ok := good[id]; ok {
			ses.Judged, ses.JudgedAt = a.SessionJudge, a.at
		}
		if a, ok := last[id]; ok && a.Failed == "read" {
			ses.Noted = true
		} else if ok && a.Failed != "" {
			ses.Failure = a.SessionJudge
		}
		var st os.FileInfo
		err := fs.ErrNotExist
		if path != "" {
			path, st, err = transcript(path)
			ses.Path = path
		}
		if err == nil && rg.Since != "" && rg.day(st.ModTime()) < rg.Since {
			out.Excluded.Subagents += agents
			continue // 기록의 마지막 활동은 고친 시각보다 늦을 수 없다
		}
		var rec *claudecode.Record
		if err == nil {
			rec, err = claudecode.ReadRecord(path, cfg.ClaudeCode.ToolPromptPrefixes)
		}
		if err == nil && judge.IsIsolated(rec.Cwd) {
			count(&out.Excluded.JudgeRuns)
			continue
		}
		out.Excluded.Subagents += agents
		worked := err == nil && slices.ContainsFunc(rec.Entries, func(e claudecode.Entry) bool { return e.Kind != claudecode.EntryUser })
		if !worked {
			missing := errors.Is(err, fs.ErrNotExist)
			switch {
			case ses.Judged != nil:
				// 판정한 뒤에 기록이 없어졌다. 다시 판정할 수는 없지만 판정은 센다.
				ses.Start, ses.End, ses.Failure = parseTS(ses.Judged.Start), parseTS(ses.Judged.End), nil
				if inRange {
					out.Sessions = append(out.Sessions, ses)
				}
			case path == "" && s.prompts == 0:
				count(&out.Excluded.NoPath) // 말한 적이 없다. 손으로 부른 훅이 남긴 줄이 이렇다
			case now.Sub(s.last) < settle:
				count(&out.Excluded.Active)
			case (missing || err == nil && rec.Messages == 0) && !s.spoke:
				count(&out.Excluded.NoTalk)
			case path != "" && missing && automated(id, path, s):
				count(&out.Excluded.Automated)
			case err != nil || rec.Messages == 0 || rec.Replies > 0 || s.acted:
				// 말을 주고받은 세션인데 경로를 모르거나, 파일이 없거나, 못 읽었거나, 에이전트의 줄을 알아보지 못했다. 조용히 빼면 "사건 0건"으로 보인다.
				ses.State, ses.Failure = StateUnreadable, nil
				if inRange {
					out.Sessions = append(out.Sessions, ses)
				}
			default:
				count(&out.Excluded.Empty)
			}
			continue
		}
		ses.Rec, ses.days = rec, map[string]bool{}
		ses.Start, ses.End = rec.Entries[0].Time, rec.Entries[0].Time
		for _, e := range rec.Entries {
			ses.days[rg.day(e.Time)] = true
			if e.Time.After(ses.End) {
				ses.End = e.Time
			}
			if e.Time.Before(ses.Start) {
				ses.Start = e.Time
			}
		}
		for _, f := range rec.Found {
			ses.delivered[f.ID] = append(ses.delivered[f.ID], delivery{at: f.Time, text: f.Text, lookup: true})
		}
		read = append(read, ses)
		if !rg.any(ses.days) {
			continue
		}
		active := now.Sub(ses.End) < settle
		if active && ses.Judged == nil {
			out.Excluded.Active++
			continue
		}
		ses.Active = active
		switch j := ses.Judged; {
		case j == nil && ses.Failure != nil:
			ses.State = StateFailed
		case j == nil:
			ses.State = StateNew
		case active:
			ses.State = StateDone // 다시 이어진 세션이다. 끝날 때까지 앞의 판정을 쓴다
		case formatTS(ses.End) > j.End:
			ses.State = StateGrown
		case j.Version < cfg.SessionJudge.Version:
			ses.State = StateOutdated
		}
		if ses.State == StateDone {
			ses.Failure = nil // 이미 판정이 있어 다시 시도할 것이 없다
		}
		out.Sessions = append(out.Sessions, ses)
	}
	share(read)
	slices.SortStableFunc(out.Sessions, func(a, b *Session) int { return a.End.Compare(b.End) })
	return out
}

// share 는 이어진 세션끼리 전달 기록을 나눈다. 세션을 갈라 이어 가면 앞의 메시지가 같은 uuid 로 새 기록에 복사되지만,
// 그때의 훅은 원장에 앞 세션의 id 로만 남아 있다. 함께 가진 마지막 메시지까지의 전달은 두 세션 모두의 것이다.
func share(sessions []*Session) {
	type pair struct{ from, to *Session }
	holders := map[string][]*Session{}
	for _, s := range sessions {
		mine := map[string]bool{}
		for _, e := range s.Rec.Entries {
			if !mine[e.UUID] {
				mine[e.UUID] = true
				holders[e.UUID] = append(holders[e.UUID], s)
			}
		}
	}
	until := map[pair]time.Time{}
	for _, s := range sessions {
		for _, e := range s.Rec.Entries {
			for _, o := range holders[e.UUID] {
				if p := (pair{o, s}); o != s && e.Time.After(until[p]) {
					until[p] = e.Time
				}
			}
		}
	}
	extra := map[*Session]map[string][]delivery{}
	for p, t := range until {
		if extra[p.to] == nil {
			extra[p.to] = map[string][]delivery{}
		}
		for id, ds := range p.from.delivered {
			for _, d := range ds {
				if d.at.Before(t) {
					extra[p.to][id] = append(extra[p.to][id], d)
				}
			}
		}
	}
	for s, m := range extra {
		for id, ds := range m {
			s.delivered[id] = append(s.delivered[id], ds...)
		}
	}
}

// NoteUnreadable 은 기록을 읽지 못한 세션 가운데 아직 적지 않은 것을 원장에 실패로 남기고 그 수를 돌려준다.
// 없어진 기록은 돌아오지 않으므로, 한 번 알린 것 때문에 실행이 매번 실패하지 않게 새 것만 가린다.
func (s Scanned) NoteUnreadable(home string, version int, now time.Time) (int, error) {
	n := 0
	for _, x := range s.Sessions {
		if x.State != StateUnreadable || x.Noted {
			continue
		}
		n++
		sj := &ledger.SessionJudge{Session: x.ID, Version: version, Start: formatTS(x.Start), End: formatTS(x.End), Failed: "read",
			Events: []ledger.JudgedEvent{}, Items: []ledger.JudgedItem{}}
		if err := ledger.Append(home, ledger.Row{Event: ledger.SessionJudgeEvent, Moment: "judge-sessions", SessJudge: sj}, now); err != nil {
			return n, fmt.Errorf("원장 쓰기 실패: %w", err)
		}
		x.Noted = true
	}
	return n, nil
}

// Only 는 고른 세션만 남기고, 판정 대상에 없는 id 를 돌려준다. 제외한 수는 고른 세션의 것이 아니라 비운다.
func (s *Scanned) Only(ids []string) (missing []string) {
	var keep []*Session
	for _, x := range s.Sessions {
		if slices.Contains(ids, x.ID) {
			keep = append(keep, x)
		}
	}
	for _, id := range ids {
		if !slices.ContainsFunc(keep, func(x *Session) bool { return x.ID == id }) {
			missing = append(missing, id)
		}
	}
	s.Sessions, s.Excluded = keep, Excluded{}
	return missing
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
		case x.Failure != nil:
			retry = append(retry, x)
		default:
			todo = append(todo, x)
		}
	}
	return append(todo, retry...), held
}

// Text 는 제외한 수를 한 줄로 적는다.
func (e Excluded) Text() string {
	return fmt.Sprintf("서브에이전트 %d, 다른 도구 %d, 말하지 않은 세션 %d, 기록 경로 모름 %d, 그림자 %d, 판정 명령이 띄운 것 %d, 기록을 남기지 않은 자동 실행 %d, 응답 없음 %d, 아직 진행 중 %d",
		e.Subagents, e.OtherTools, e.NoTalk, e.NoPath, e.Shadow, e.JudgeRuns, e.Automated, e.Empty, e.Active)
}

func trimmed(s string) string { return strings.TrimSpace(s) }

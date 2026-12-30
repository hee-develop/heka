package main

import (
	"context"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/audit"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
	"github.com/hee-develop/heka/internal/register"
	"github.com/hee-develop/heka/internal/review"
)

func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return s == "" || err == nil
}

func location(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	return time.LoadLocation(name)
}

// auditSetup 은 두 명령이 함께 쓰는 준비다. 읽기만 한다.
func auditSetup(rg audit.Range, now time.Time) (string, *config.Config, []ledger.Row, audit.Scanned, error) {
	home, err := config.Home()
	if err != nil {
		return "", nil, nil, audit.Scanned{}, err
	}
	cfg, err := config.Load(home)
	if err != nil {
		return "", nil, nil, audit.Scanned{}, err
	}
	if err := cfg.SessionJudge.Err(); err != nil {
		return "", nil, nil, audit.Scanned{}, err
	}
	rows := ledger.ReadAll(home)
	return home, cfg, rows, audit.Scan(home, cfg, rows, rg, now), nil
}

// aggregate 는 설정의 기준으로 집계한다.
func aggregate(home string, cfg *config.Config, rows []ledger.Row, sc audit.Scanned, o audit.Options) audit.Report {
	c := cfg.SessionJudge
	o.MinCoverage, o.Version, o.Scope = c.MinCoverage, c.Version, c.ModelScope
	o.NoSuchItems, _ = audit.MissingScopeItems(home, cfg) // 항목을 읽지 못해도 집계는 할 수 있다
	if len(o.Scope) > 0 {
		o.Merged = audit.Merged(home, rows)
	}
	return audit.Aggregate(sc, o)
}

// noHistory 는 데이터 저장소의 이력을 읽지 못했음을 알린다. 판정은 지금 있는 항목만으로 계속한다.
func noHistory(stderr io.Writer, err error) {
	if err != nil {
		fmt.Fprintln(stderr, "heka judge-sessions: 데이터 폴더의 git 이력을 읽지 못해 지워진 항목은 후보에서 빠집니다. 옛 세션의 \"미등록\"이 늘 수 있습니다:", err)
	}
}

// dryRun 은 `heka judge-sessions --dry-run --json` 의 결과다.
type dryRun struct {
	Zone        string         `json:"zone"`
	Targets     int            `json:"targets"`
	Unreadable  int            `json:"unreadable"`
	OnePrompt   int            `json:"unreadable_one_prompt"`
	Pending     int            `json:"pending"`
	Held        int            `json:"held_outdated"`
	RecordChars int            `json:"record_chars"`
	InputChars  int            `json:"input_chars"`
	Calls       int            `json:"calls"`
	Rewound     int            `json:"rewound"` // 판정할 것 가운데 대화를 되감은 세션
	Limit       int            `json:"limit"`
	LimitChars  int            `json:"limit_input_chars"`
	LimitCalls  int            `json:"limit_calls"`
	Excluded    audit.Excluded `json:"excluded"`
	Sessions    []audit.Plan   `json:"sessions"`
}

// runJudgeSessions 는 `heka judge-sessions` 를 실행한다. 끝난 세션을 판정 명령에 물어 원장에 남기고 보고서를 쓴다.
// 대상이 있는데 판정이 모자라거나 실패가 있으면 종료 코드가 1 이다.
func runJudgeSessions(args []string, stdout, stderr io.Writer) int {
	var rg audit.Range
	var limit int
	var tz string
	var chosen multi
	var dry, rejudge, asJSON, printAgent, notify bool
	fs := flag.NewFlagSet("judge-sessions", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&rg.Since, "since", "", "이 날짜(YYYY-MM-DD) 이후에 활동한 세션만")
	fs.StringVar(&tz, "tz", "", "날짜를 묶을 시간대(UTC, Asia/Seoul 같은 이름). 없으면 이 기계의 현지 시각")
	fs.StringVar(&rg.Until, "until", "", "이 날짜까지 활동한 세션만")
	fs.IntVar(&limit, "limit", 0, "한 번에 판정할 세션 수의 상한. 0 이면 설정의 session_judge.max_sessions")
	fs.Var(&chosen, "session", "이 id 의 세션만 판정한다(여러 번 줄 수 있음). --limit 과 날짜 범위보다 우선하고 그날의 보고서는 쓰지 않는다")
	fs.BoolVar(&notify, "notify", false, "판정이 모자라거나 실패하면 review.notify_command 로 알린다. 예약 실행에서 쓴다")
	fs.BoolVar(&dry, "dry-run", false, "판정 명령을 부르지 않고 대상과 드는 양만 보인다. 아무것도 쓰지 않는다")
	fs.BoolVar(&rejudge, "rejudge", false, "옛 판으로 판정된 세션도 지금 판으로 다시 판정한다")
	fs.BoolVar(&asJSON, "json", false, "JSON 으로 출력")
	fs.BoolVar(&printAgent, "print-launchagent", false, "매일 밤 돌리는 macOS LaunchAgent 정의를 출력만 한다(--since, --limit, --tz 와 --notify 가 들어간다)")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	rg.Loc, err = location(tz)
	if err != nil || len(pos) > 0 || !validDate(rg.Since) || !validDate(rg.Until) || limit < 0 || (printAgent && len(chosen) > 0) {
		fmt.Fprintln(stderr, "heka judge-sessions: 사용법: heka judge-sessions [--session ID]... [--since YYYY-MM-DD] [--until YYYY-MM-DD] [--tz 시간대] [--limit N] [--dry-run] [--rejudge] [--notify] [--json] [--print-launchagent]")
		return 2
	}
	if printAgent {
		return printLaunchAgent(stdout, stderr, rg.Since, tz, limit)
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "heka judge-sessions:", err)
		return 1
	}
	if len(chosen) > 0 && (limit > 0 || rg.Since != "" || rg.Until != "") {
		fmt.Fprintln(stderr, "heka judge-sessions: --session 을 주어 --limit, --since, --until 은 쓰지 않습니다.")
		limit, rg.Since, rg.Until = 0, "", ""
	}
	now := time.Now()
	home, err := config.Home()
	if err != nil {
		return fail(err)
	}
	if !dry { // 세션 기록을 훑기 전에 꺼져 있는지부터 본다
		cfg, err := config.Load(home)
		if err != nil {
			return fail(err)
		}
		if err := cfg.SessionJudge.Err(); err != nil {
			return fail(err)
		}
		if len(cfg.SessionJudge.Command) == 0 {
			fmt.Fprintln(stderr, "heka judge-sessions: 판정 명령이 설정되지 않음(config.yaml 의 session_judge.command). 드는 양은 --dry-run 으로 볼 수 있습니다.")
			return 1
		}
		release, err := audit.Lock(home) // 원장을 읽기 전에 잡아야 앞 실행이 판정한 것을 다시 하지 않는다
		if err != nil {
			return fail(err)
		}
		defer release()
	}
	home, cfg, rows, sc, err := auditSetup(rg, now)
	if err != nil {
		return fail(err)
	}
	if len(chosen) > 0 {
		if missing := sc.Only(chosen); len(missing) > 0 {
			return fail(fmt.Errorf("판정할 수 있는 세션이 아님(원장에 없거나, 제외되거나, 아직 진행 중): %s", strings.Join(missing, ", ")))
		}
		limit = len(sc.Sessions)
	}
	if limit == 0 {
		limit = cfg.SessionJudge.MaxSessions
	}
	todo, held := sc.Pending(rejudge)
	if len(chosen) > 0 {
		for _, s := range sc.Sessions {
			if !slices.Contains(todo, s) {
				why := fmt.Sprintf("이미 지금 판(%d)으로 판정함. 다시 하려면 session_judge.version 을 올리고 --rejudge", cfg.SessionJudge.Version)
				switch {
				case s.State == audit.StateUnreadable:
					why = "기록을 읽지 못함"
				case s.Rec == nil:
					why = "판정한 뒤에 기록이 없어짐"
				case s.Active:
					why = "판정한 뒤 다시 이어져 아직 진행 중"
				case s.State == audit.StateOutdated:
					why = "옛 판으로 판정함. 다시 하려면 --rejudge"
				}
				fmt.Fprintf(stderr, "heka judge-sessions: %s 는 판정하지 않습니다(%s)\n", s.ID, why)
			}
		}
	}
	if dry {
		plans, herr, err := audit.Plans(home, cfg, rows, todo)
		if err != nil {
			return fail(err)
		}
		noHistory(stderr, herr)
		d := dryRun{Targets: len(sc.Sessions), Pending: len(todo), Held: held, Limit: limit, Excluded: sc.Excluded, Sessions: plans}
		d.Zone = audit.Aggregate(sc, audit.Options{}).Zone
		for _, s := range sc.Sessions {
			if s.State == audit.StateUnreadable {
				d.Unreadable++
				if s.Prompts <= 1 {
					d.OnePrompt++
				}
			}
		}
		for i, p := range plans {
			d.RecordChars += p.RecordChars
			d.InputChars += p.InputChars
			d.Calls += p.Calls
			if p.Rewinds > 0 {
				d.Rewound++
			}
			if i < limit {
				d.LimitChars += p.InputChars
				d.LimitCalls += p.Calls
			}
		}
		if asJSON {
			_ = printJSON(stdout, d)
			return 0
		}
		fmt.Fprintf(stdout, "대상 세션 %d개, 그중 판정할 것 %d개 (기록을 읽지 못한 것 %d개이고 그중 프롬프트가 한 번 이하인 것 %d개, 옛 판이라 --rejudge 를 기다리는 것 %d개). 날짜는 %s\n", d.Targets, d.Pending, d.Unreadable, d.OnePrompt, d.Held, d.Zone)
		fmt.Fprintf(stdout, "모두 판정하면: 세션 기록 %d자, 1차 입력 전체 %d자, 1차 호출 %d번. 대화를 되감은 세션 %d개\n", d.RecordChars, d.InputChars, d.Calls, d.Rewound)
		fmt.Fprintf(stdout, "이번 상한(%d개)만큼이면: 1차 입력 %d자, 1차 호출 %d번\n", limit, d.LimitChars, d.LimitCalls)
		fmt.Fprintln(stdout, "2차 호출은 찾은 사건마다 1번씩 더 들고, 미리 알 수 없습니다.")
		fmt.Fprintln(stdout, "제외:", d.Excluded.Text())
		return 0
	}

	waiting := len(todo)
	if len(todo) > limit {
		todo = todo[:limit]
	}
	unread, err := sc.NoteUnreadable(home, cfg.SessionJudge.Version, now)
	if err != nil {
		return fail(err)
	}
	done, failed := 0, 0
	if len(todo) > 0 {
		j, err := audit.NewJudge(home, cfg, rows)
		if err != nil {
			return fail(err)
		}
		defer j.Close()
		noHistory(stderr, j.HistoryErr())
		for _, s := range todo {
			if err := j.Run(context.Background(), s, time.Now()); err != nil {
				failed++
				fmt.Fprintf(stderr, "heka judge-sessions: %s 판정 실패(자세한 것은 %s)\n", s.ID, audit.EvidencePath(home, s.ID, "failed"))
				continue
			}
			done++
		}
	}
	rep := aggregate(home, cfg, rows, sc, audit.Options{})
	var path string
	var werr error
	if len(chosen) == 0 { // 고른 세션만의 집계로 그날의 보고서를 덮지 않는다
		path, werr = audit.WriteReport(home, rep, now)
	}
	if werr != nil {
		fmt.Fprintln(stderr, "heka judge-sessions: 보고서를 쓰지 못함:", werr)
	}
	if asJSON {
		_ = printJSON(stdout, rep)
	} else {
		fmt.Fprint(stdout, rep.Text())
		fmt.Fprintf(stdout, "이번 실행: 판정 %d, 실패 %d, 새로 드러난 읽기 실패 %d, 남은 것 %d, 다시 판정하지 않은 옛 판 %d\n", done, failed, unread, waiting-done-failed, held)
		if path != "" && werr == nil {
			fmt.Fprintln(stdout, "보고서:", path)
		}
	}
	bad := failed > 0 || unread > 0 || werr != nil || rep.LowCoverage(cfg.SessionJudge.MinCoverage)
	if !bad {
		return 0
	}
	if notify && len(cfg.Review.NotifyCommand) > 0 {
		text := fmt.Sprintf("heka 세션 판정: 이번에 %d개 판정, %d개 실패, 읽지 못한 기록 %d개. 커버리지 %d%% (%d/%d). 터미널에서 heka incidents",
			done, failed, unread, rep.Total.Coverage, rep.Total.Judged, rep.Total.Targets)
		_ = review.Notify(register.Env{Home: home, Cfg: cfg, Now: now}, io.Discard, text, "session_judge", failed+unread)
	}
	return 1
}

// runIncidents 는 `heka incidents` 를 실행한다. 원장에 남은 세션 판정을 모아 보인다. 판정 명령은 부르지 않는다.
func runIncidents(args []string, stdout, stderr io.Writer) int {
	var rg audit.Range
	var by, split, tz string
	var asJSON, write bool
	fs := flag.NewFlagSet("incidents", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&rg.Since, "since", "", "이 날짜(YYYY-MM-DD)부터")
	fs.StringVar(&tz, "tz", "", "날짜를 묶을 시간대(UTC, Asia/Seoul 같은 이름). 없으면 이 기계의 현지 시각")
	fs.StringVar(&rg.Until, "until", "", "이 날짜까지")
	fs.StringVar(&by, "by", "", "day 또는 week 로 나눠 보인다")
	fs.StringVar(&split, "split", "", "이 날짜의 앞과 그날부터를 나눠 보인다")
	fs.BoolVar(&asJSON, "json", false, "JSON 으로 출력")
	fs.BoolVar(&write, "write", false, "같은 내용을 audits/YYYY-MM-DD.md 로도 쓴다")
	pos, err := parseMixed(fs, args)
	if err != nil {
		return 2
	}
	rg.Loc, err = location(tz)
	if err != nil || len(pos) > 0 || !validDate(rg.Since) || !validDate(rg.Until) || !validDate(split) || (by != "" && by != "day" && by != "week") {
		fmt.Fprintln(stderr, "heka incidents: 사용법: heka incidents [--by day|week] [--split YYYY-MM-DD] [--since YYYY-MM-DD] [--until YYYY-MM-DD] [--tz 시간대] [--json] [--write]")
		return 2
	}
	now := time.Now()
	home, cfg, rows, sc, err := auditSetup(rg, now)
	if err != nil {
		fmt.Fprintln(stderr, "heka incidents:", err)
		return 1
	}
	rep := aggregate(home, cfg, rows, sc, audit.Options{By: by, Split: split})
	if asJSON {
		_ = printJSON(stdout, rep)
	} else {
		fmt.Fprint(stdout, rep.Text())
	}
	if write {
		if _, err := audit.WriteReport(home, rep, now); err != nil {
			fmt.Fprintln(stderr, "heka incidents: 보고서를 쓰지 못함:", err)
			return 1
		}
	}
	return 0
}

// printLaunchAgent 는 매일 밤 판정을 돌리는 LaunchAgent 정의를 출력한다. 등록하지는 않는다.
func printLaunchAgent(stdout, stderr io.Writer, since, tz string, limit int) int {
	exe, err := os.Executable()
	if err == nil {
		var home string
		if home, err = config.Home(); err == nil {
			args := []string{exe, "judge-sessions", "--notify"}
			if since != "" {
				args = append(args, "--since", since)
			}
			if tz != "" {
				args = append(args, "--tz", tz)
			}
			if limit > 0 {
				args = append(args, "--limit", strconv.Itoa(limit))
			}
			esc := func(s string) string {
				var b strings.Builder
				_ = xml.EscapeText(&b, []byte(s))
				return b.String()
			}
			var list strings.Builder
			for _, a := range args {
				list.WriteString("    <string>" + esc(a) + "</string>\n")
			}
			fmt.Fprintf(stdout, `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>heka.judge-sessions</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HEKA_HOME</key>
    <string>%s</string>
  </dict>
  <key>StartCalendarInterval</key>
  <dict>
    <key>Hour</key>
    <integer>3</integer>
    <key>Minute</key>
    <integer>30</integer>
  </dict>
  <key>StandardOutPath</key>
  <string>/dev/null</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
</dict>
</plist>
`, list.String(), esc(home), esc(home+"/judge-sessions.log"))
			return 0
		}
	}
	fmt.Fprintln(stderr, "heka judge-sessions:", err)
	return 1
}

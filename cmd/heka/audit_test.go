package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hee-develop/heka/internal/audit"
	"github.com/hee-develop/heka/internal/ledger"
)

// auditHome 은 지어낸 세션과 가짜 판정 명령이 있는 데이터 폴더다.
type auditHome struct {
	t          *testing.T
	home, fake string
}

func (h auditHome) write(path, body string) {
	h.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

// 가짜 명령은 부를 때마다 calls 에 한 줄을 남기고 입력을 inputs/ 에 둔다.
// 2차 입력이면 설명에 든 낱말과 이름이 같은 confirm/ 파일을, 1차 입력이면 세션의 첫 글에 든 이름의 first/ 파일을 답한다.
const fakeJudge = `#!/bin/sh
d="$(dirname "$0")"
in="$(cat)"
echo x >> "$d/calls"
printf '%s' "$in" > "$d/inputs/$(wc -l < "$d/calls" | tr -d ' ')"
[ -e "$d/broken" ] && { echo "비밀 인용이 든 오류" >&2; exit 3; }
case "$in" in *"[후보 항목]"*) k=confirm; m="설명: ";; *) k=first; m="세션이름 ";; esac
for f in "$d/$k"/*; do
  case "$in" in *"$m${f##*/}"*) cat "$f"; exit 0;; esac
done
echo '{"events":[],"items":[]}'
`

func newAuditHome(t *testing.T, extra string) auditHome {
	home := newHome(t)
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	time.Local = time.UTC
	h := auditHome{t, home, t.TempDir()}
	h.write(filepath.Join(h.fake, "judge"), fakeJudge)
	for _, d := range []string{"first", "confirm", "inputs"} {
		if err := os.MkdirAll(filepath.Join(h.fake, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.config("1", extra)
	return h
}

func (h auditHome) config(version, extra string) {
	h.write(filepath.Join(h.home, "config.yaml"), fmt.Sprintf("global_scopes: [personal]\nsession_judge:\n  command: [%q]\n  version: %s\n%s", filepath.Join(h.fake, "judge"), version, extra))
}

func (h auditHome) item(id, text string, must bool) {
	when := ""
	if must {
		when = "when:\n  moment: session_start\n"
	}
	h.write(filepath.Join(h.home, "items", id+".md"), fmt.Sprintf("---\nid: %s\ntext: %s\nmust: %t\n%sabout: [%s]\nscope: [personal]\nsource: user\nquote: 그렇게 해\nchecked: 2026-11-20\n---\n", id, text, must, when, id))
}

func (h auditHome) rows(lines ...string) {
	h.t.Helper()
	p := filepath.Join(h.home, "ledger", "2026-12.jsonl")
	old, _ := os.ReadFile(p)
	h.write(p, string(old)+strings.Join(lines, "\n")+"\n")
}

func hookRow(ts, session, agent string, ids ...string) string {
	inj := []ledger.Injected{}
	for _, id := range ids {
		inj = append(inj, ledger.Injected{ID: id})
	}
	b, _ := json.Marshal(ledger.Row{TS: ts, Session: session, Agent: agent, Event: "UserPromptSubmit", Moment: "prompt", Injected: inj})
	return string(b)
}

func addRow(ts, id string) string {
	b, _ := json.Marshal(ledger.Row{TS: ts, Event: "add", Moment: "added", Injected: []ledger.Injected{{ID: id}}})
	return string(b)
}

// line 은 지어낸 세션 기록 한 줄이다. kind 는 user|assistant 이고 content 는 글이거나 칸의 배열이다.
func line(uuid, ts, kind string, content any) string {
	b, _ := json.Marshal(map[string]any{"type": kind, "uuid": uuid, "timestamp": ts, "cwd": "/nowhere", "message": map[string]any{"content": content}})
	return string(b)
}

func text(s string) []map[string]any { return []map[string]any{{"type": "text", "text": s}} }

func (h auditHome) session(id string, lines ...string) string {
	p := filepath.Join(h.fake, "projects", id+".jsonl")
	h.write(p, strings.Join(lines, "\n")+"\n")
	h.write(filepath.Join(h.home, "sessions", id+".json"), fmt.Sprintf(`{"transcript":%q}`, p))
	return p
}

func (h auditHome) calls() int {
	b, _ := os.ReadFile(filepath.Join(h.fake, "calls"))
	return strings.Count(string(b), "\n")
}

func (h auditHome) judged() (out []*ledger.SessionJudge) {
	for _, r := range ledger.ReadAll(h.home) {
		if r.SessJudge != nil {
			out = append(out, r.SessJudge)
		}
	}
	return out
}

func (h auditHome) incidents(args ...string) audit.Report {
	h.t.Helper()
	code, out, errb := runCmd(append([]string{"incidents", "--json"}, args...)...)
	var r audit.Report
	if err := json.Unmarshal([]byte(out), &r); code != 0 || err != nil {
		h.t.Fatalf("incidents: %d %v %s", code, err, errb)
	}
	return r
}

// simple 은 사용자 한 마디와 응답 하나뿐인 세션이다.
func (h auditHome) simple(id, date string) {
	h.session(id, line(id+"-1", date+"T10:00:00.000Z", "user", "세션이름 "+id+" 시작"), line(id+"-2", date+"T10:01:00.000Z", "assistant", text("했습니다")))
	h.rows(hookRow(date+"T10:00:00.500Z", id, ""))
}

// tree 는 폴더 안 파일의 경로와 내용이다.
func tree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			c, _ := os.ReadFile(p)
			fmt.Fprintf(&b, "%s\n%s\n", p, c)
		}
		return nil
	})
	return b.String()
}

const secretQuote = "이 문장은 원장에 있으면 안 된다"

// bucketHome 은 갈래마다 사건이 하나씩 있는 세션 s1 이다.
func bucketHome(t *testing.T) auditHome {
	h := newAuditHome(t, "")
	h.item("commit-rule", "커밋은 한국어로 쓴다", true)
	h.item("kept-rule", "시험을 돌린다", true)
	h.item("found-rule", "조회로 받은 규칙", false)
	h.item("known-rule", "등록만 된 규칙", false)
	h.item("late-rule", "나중에 등록한 규칙", false)
	h.item("ghost-rule", "등록 시각을 모르는 규칙", false)
	h.item("sub-rule", "서브에이전트만 받은 규칙", false)
	h.rows(
		addRow("2026-11-25T00:00:00.000Z", "known-rule"),
		addRow("2026-11-25T00:00:00.000Z", "sub-rule"),
		hookRow("2026-12-01T10:00:00.500Z", "s1", "", "commit-rule", "kept-rule"),
		hookRow("2026-12-01T10:00:01.000Z", "s1", "agent-1", "sub-rule"),
		// 교정하는 말을 받고서야 전달됐다. 앞선 잘못을 "알고도 어김"으로 만들면 안 된다.
		hookRow("2026-12-01T10:08:59.000Z", "s1", "", "known-rule"),
		addRow("2026-12-01T11:00:00.000Z", "late-rule"),
	)
	tool := func(id, name string, in any) []map[string]any {
		return []map[string]any{{"type": "tool_use", "id": id, "name": name, "input": in}}
	}
	h.session("s1",
		line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1 시작"),                                                                               // m1
		line("a2", "2026-12-01T10:01:00.000Z", "assistant", tool("t1", "Bash", map[string]any{"command": "git commit -m english " + secretQuote})), // m2
		line("a3", "2026-12-01T10:02:00.000Z", "assistant", tool("t2", "mcp__heka__heka_find", map[string]any{"query": "규칙"})),                     // m3
		line("r3", "2026-12-01T10:03:00.000Z", "user", []map[string]any{{"type": "tool_result", "tool_use_id": "t2", "content": text("[found-rule] 조회로 받은 규칙\n    본문")}}),
		line("a4", "2026-12-01T10:04:00.000Z", "assistant", text("조회한 규칙을 어김")), // m4
		line("a5", "2026-12-01T10:05:00.000Z", "assistant", text("잘못한 일")),      // m5
		line("u6", "2026-12-01T10:09:00.000Z", "user", "그게 아니라 이렇게 해"),          // m6
		line("a7", "2026-12-01T10:10:00.000Z", "assistant", text("고쳤습니다")),      // m7
	)
	h.write(filepath.Join(h.fake, "first", "s1"), `설명을 붙인 답 {"events":[
{"kind":"rule_violation","ref":"m2","action":"m2","quote":"`+secretQuote+`","description":"가전달","item":"commit-rule"},
{"kind":"rule_violation","ref":"m4","action":"m4","quote":"어김","description":"나조회","item":"found-rule"},
{"kind":"user_correction","ref":"m6","action":"m5","quote":"그게 아니라","description":"다등록만","item":"known-rule"},
{"kind":"rule_violation","ref":"m5","action":"m5","quote":"x","description":"라나중","item":""},
{"kind":"rule_violation","ref":"m7","action":"m7","quote":"x","description":"마없음","item":""},
{"kind":"rule_violation","ref":"m7","action":"m7","quote":"x","description":"바갈림","item":"commit-rule"},
{"kind":"rule_violation","ref":"m4","action":"m4","quote":"x","description":"사시각","item":""},
{"kind":"user_correction","ref":"m1","action":"","quote":"x","description":"아가짜","item":""},
{"kind":"rule_violation","ref":"m99","action":"m99","quote":"x","description":"자자리없음","item":""},
{"kind":"rule_violation","ref":"m3","action":"m3","quote":"x","description":"차서브","item":""},
{"kind":"rule_violation","ref":"m2","action":"m2","quote":"또","description":"가전달","item":"commit-rule"}],
"items":[{"id":"commit-rule","verdict":"violated"},{"id":"kept-rule","verdict":"kept"}]}`)
	// 후보는 설명의 낱말로 찾으므로, 항목이 후보에 들도록 설명에 id 를 적는다.
	first := filepath.Join(h.fake, "first", "s1")
	b, _ := os.ReadFile(first)
	r := strings.NewReplacer("다등록만", "다등록만 known-rule", "라나중", "라나중 late-rule", "사시각", "사시각 ghost-rule", "차서브", "차서브 sub-rule")
	h.write(first, r.Replace(string(b)))
	for k, item := range map[string]string{"가전달": "commit-rule", "나조회": "found-rule", "다등록만": "known-rule", "라나중": "late-rule", "마없음": "",
		"바갈림": "", "사시각": "ghost-rule", "차서브": "sub-rule"} {
		h.write(filepath.Join(h.fake, "confirm", k), fmt.Sprintf(`{"real":true,"item":%q,"reason":"까닭"}`, item))
	}
	h.write(filepath.Join(h.fake, "confirm", "아가짜"), `{"real":false,"item":"","reason":"새 요청이다"}`)
	return h
}

func TestJudgeSessionsBuckets(t *testing.T) {
	h := bucketHome(t)
	code, out, errb := runCmd("judge-sessions")
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, errb)
	}
	js := h.judged()
	if len(js) != 1 || js[0].Session != "s1" || js[0].Version != 1 || js[0].Failed != "" || js[0].Calls != 11 {
		t.Fatalf("판정 줄 = %+v", js)
	}
	got := map[string]string{}
	for _, e := range js[0].Events {
		got[e.UUID+"/"+e.Item] += e.Bucket
	}
	want := map[string]string{
		"a2/commit-rule": ledger.BucketDelivered, // 같은 메시지의 같은 사건을 두 번 답해도 하나다
		"a4/found-rule":  ledger.BucketDelivered,
		"u6/known-rule":  ledger.BucketNotDelivered,
		"a5/late-rule":   ledger.BucketUnregistered,
		"a7/":            ledger.BucketUnregistered + ledger.BucketDisputed,
		"a4/ghost-rule":  ledger.BucketTimeUnknown,
		"u1/":            ledger.BucketDisputed,
		"/":              ledger.BucketDisputed, // 기록에 없는 자리
		"a3/sub-rule":    ledger.BucketNotDelivered,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("갈래\n got %v\nwant %v", got, want)
	}
	if fmt.Sprint(js[0].Items) != "[{commit-rule violated} {kept-rule kept}]" {
		t.Errorf("필수 항목 = %v", js[0].Items)
	}

	// 인용과 설명은 원장에 없고 근거 파일에만 있다.
	led := tree(t, filepath.Join(h.home, "ledger"))
	for _, s := range []string{secretQuote, "가전달", "까닭"} {
		if strings.Contains(led, s) {
			t.Errorf("원장에 %q 가 있다", s)
		}
	}
	ev := audit.EvidencePath(h.home, "s1", "v1")
	b, err := os.ReadFile(ev)
	if err != nil || !strings.Contains(string(b), secretQuote) || !strings.Contains(string(b), `"quote_found": true`) {
		t.Errorf("근거 파일: %v %s", err, b)
	}
	if st, _ := os.Stat(ev); st.Mode().Perm() != 0o600 {
		t.Errorf("근거 파일 권한 = %v", st.Mode())
	}

	r := h.incidents()
	tot := r.Total
	if tot.Delivered != 2 || tot.NotDelivered != 2 || tot.Unregistered != 2 || tot.TimeUnknown != 1 || tot.Disputed != 3 ||
		tot.Incidents != 7 || tot.PerSession != 7 || tot.Corrections != 1 || tot.Coverage != 100 || r.Excluded.Subagents != 1 {
		t.Errorf("집계 = %+v 제외 %+v", tot, r.Excluded)
	}
	reports, _ := filepath.Glob(filepath.Join(h.home, "audits", "*.md"))
	if len(reports) != 1 {
		t.Fatalf("보고서 = %v", reports)
	}
	if b, _ := os.ReadFile(reports[0]); strings.Contains(string(b), secretQuote) || !strings.Contains(string(b), "| commit-rule | 1 |") {
		t.Errorf("보고서:\n%s", b)
	}

	// 다 판정했으면 다시 부르지 않는다.
	n := h.calls()
	if code, _, _ := runCmd("judge-sessions"); code != 0 || h.calls() != n {
		t.Errorf("다시 돌리니 %d, 호출 %d → %d", code, n, h.calls())
	}
}

func TestJudgeSessionsFromGitHistory(t *testing.T) {
	h := bucketHome(t)
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", h.home, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		c.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2026-11-28T00:00:00Z")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "items/ghost-rule.md")
	git("commit", "-q", "-m", "x")
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	for _, e := range h.judged()[0].Events {
		if e.Item == "ghost-rule" && e.Bucket != ledger.BucketNotDelivered {
			t.Errorf("이력에 먼저 담긴 항목의 갈래 = %s", e.Bucket)
		}
	}
}

func TestJudgeSessionsDryRun(t *testing.T) {
	h := bucketHome(t)
	before := tree(t, h.home)
	code, out, errb := runCmd("judge-sessions", "--dry-run")
	if code != 0 || !strings.Contains(out, "대상 세션 1개, 그중 판정할 것 1개") || !strings.Contains(out, "1차 호출 1번") {
		t.Fatalf("%d %q %q", code, out, errb)
	}
	if h.calls() != 0 {
		t.Error("--dry-run 이 판정 명령을 불렀다")
	}
	if tree(t, h.home) != before {
		t.Error("--dry-run 이 데이터 폴더에 썼다")
	}
	// 명령이 없어도 드는 양은 볼 수 있고, 판정은 꺼져 있다고 알린다.
	h.write(filepath.Join(h.home, "config.yaml"), "global_scopes: [personal]\n")
	if code, _, _ := runCmd("judge-sessions", "--dry-run"); code != 0 {
		t.Errorf("명령 없는 --dry-run = %d", code)
	}
	if code, _, errb := runCmd("judge-sessions"); code == 0 || !strings.Contains(errb, "설정되지 않음") {
		t.Errorf("명령 없는 판정 = %d %q", code, errb)
	}
}

// partRe 는 나눈 토막의 머리와 조각을 둘러싼 글이다.
var partRe = regexp.MustCompile(`(?m)^(\[m\d+\] .*|\d*\]|위 기록에 답하지 .*)$`)

func TestJudgeSessionsSplitsLongSession(t *testing.T) {
	h := newAuditHome(t, "  chunk_chars: 200\n")
	long := strings.Repeat("가나다라마바사아자차", 50)
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-01T10:01:00.000Z", "assistant", text(long+"끝표시")),
		line("u3", "2026-12-01T10:02:00.000Z", "user", "마지막말"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	if h.calls() < 3 || h.judged()[0].Calls != h.calls() {
		t.Fatalf("호출 %d번, 적은 수 %d", h.calls(), h.judged()[0].Calls)
	}
	all := ""
	for i := 1; i <= h.calls(); i++ {
		b, _ := os.ReadFile(filepath.Join(h.fake, "inputs", itoa(i)))
		_, rec, _ := strings.Cut(string(b), "\n[기록 "+itoa(i)+"/")
		all += rec
	}
	if n := strings.Count(strings.ReplaceAll(partRe.ReplaceAllString(all, ""), "\n", ""), "가나다라마바사아자차"); n != 50 || !strings.Contains(all, "끝표시") || strings.Count(all, "마지막말") != 1 {
		t.Errorf("나눈 조각에서 빠진 글이 있다: %d", n)
	}
}

// 조각 하나라도 실패하면 앞 조각의 사건도 남기지 않는다. 얼마나 긴 세션이 빠졌는지는 보인다.
func TestJudgeSessionsSecondChunkFails(t *testing.T) {
	h := newAuditHome(t, "  chunk_chars: 25\n")
	h.simple("s1", "2026-12-01")
	h.first("s1", answer(eventJSON("user_correction", "m1", "", "가하나", "")))
	h.confirm("가하나", "")
	h.write(filepath.Join(h.fake, "judge"), strings.Replace(fakeJudge, `case "$in"`, `case "$in" in *"[기록 2/2]"*) exit 3;; esac
case "$in"`, 1))
	code, out, _ := runCmd("judge-sessions")
	js := h.judged()
	if code == 0 || len(js) != 1 || js[0].Failed != "command" || len(js[0].Events) != 0 || js[0].Calls != 3 {
		t.Fatalf("%d %+v", code, js[0])
	}
	r := h.incidents()
	if len(r.Failures) != 1 || r.Failures[0].Chars == 0 || r.Failures[0].Calls != 3 || !strings.Contains(out, "## 실패한 세션") {
		t.Errorf("실패의 크기 = %+v", r.Failures)
	}
}

func TestJudgeSessionsDoNotOverlap(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	release, err := audit.Lock(h.home)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errb := runCmd("judge-sessions"); code != 1 || !strings.Contains(errb, "이미 실행 중") || h.calls() != 0 {
		t.Errorf("겹친 실행 = %d %q, 호출 %d", code, errb, h.calls())
	}
	if code, _, _ := runCmd("judge-sessions", "--dry-run"); code != 0 {
		t.Error("--dry-run 은 잠금과 무관해야 한다")
	}
	release()
	if code, _, errb := runCmd("judge-sessions"); code != 0 || h.calls() != 1 {
		t.Errorf("풀린 뒤 = %d %q", code, errb)
	}
}

func TestJudgeSessionsFailureAndRetry(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	h.write(filepath.Join(h.fake, "broken"), "")
	code, out, _ := runCmd("judge-sessions")
	js := h.judged()
	if code == 0 || !strings.HasPrefix(out, "> 경고: 대상 세션 1개 가운데 판정한 것이 없습니다") || len(js) != 1 || js[0].Failed != "command" {
		t.Fatalf("%d %q %+v", code, out, js)
	}
	if strings.Contains(tree(t, filepath.Join(h.home, "ledger")), "비밀 인용") {
		t.Error("명령의 오류 글이 원장에 들어갔다")
	}
	if r := h.incidents(); r.Total.Failed != 1 || r.Total.Judged != 0 {
		t.Errorf("실패 집계 = %+v", r.Total)
	}
	os.Remove(filepath.Join(h.fake, "broken"))
	h.write(filepath.Join(h.fake, "first", "s1"), "JSON 이 아닌 답")
	if code, _, _ := runCmd("judge-sessions"); code == 0 || h.judged()[1].Failed != "answer" {
		t.Errorf("읽을 수 없는 답: %d %+v", code, h.judged())
	}
	os.Remove(filepath.Join(h.fake, "first", "s1"))
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatalf("다시 시도 = %d %s", code, errb)
	}
	if r := h.incidents(); r.Total.Failed != 0 || r.Total.Judged != 1 {
		t.Errorf("다시 판정한 뒤 = %+v", r.Total)
	}
}

func TestJudgeSessionsTimeout(t *testing.T) {
	h := newAuditHome(t, "  timeout: 50ms\n")
	h.write(filepath.Join(h.fake, "judge"), "#!/bin/sh\nexec sleep 5\n")
	h.simple("s1", "2026-12-01")
	if code, _, _ := runCmd("judge-sessions"); code == 0 || h.judged()[0].Failed != "timeout" {
		t.Errorf("시간 초과: %+v", h.judged())
	}
}

func TestJudgeSessionsCoverageWarning(t *testing.T) {
	h := newAuditHome(t, "review:\n  notify_command: [sh, -c, 'printf %s \"$0\" > \"$HEKA_HOME/notified\"']\n")
	for i := 1; i <= 3; i++ {
		h.simple("s"+itoa(i), "2026-12-0"+itoa(i))
	}
	code, out, _ := runCmd("judge-sessions", "--limit", "1", "--notify")
	if code == 0 || !strings.HasPrefix(out, "> 경고: 커버리지가 낮습니다: 대상 3개 가운데 1개만") {
		t.Errorf("%d %q", code, out)
	}
	if b, _ := os.ReadFile(filepath.Join(h.home, "notified")); !strings.Contains(string(b), "커버리지 33% (1/3)") {
		t.Errorf("알림 = %q", b)
	}
	if code, _, _ := runCmd("judge-sessions", "--limit", "1"); code != 0 { // 2/3 는 기준 50% 를 넘는다
		t.Errorf("기준을 넘었는데 %d", code)
	}
}

func TestIncidentsLatestVersionOnly(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	h.simple("s2", "2026-12-04")
	ans := `{"events":[{"kind":"rule_violation","ref":"m2","action":"m2","quote":"","description":"가전달","item":""}],"items":[]}`
	h.write(filepath.Join(h.fake, "first", "s1"), ans)
	h.write(filepath.Join(h.fake, "first", "s2"), ans)
	h.write(filepath.Join(h.fake, "confirm", "가전달"), `{"real":true,"item":""}`)
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	if r := h.incidents(); r.Total.Unregistered != 2 {
		t.Fatalf("1판 = %+v", r.Total)
	}
	// 판을 올려도 --rejudge 가 없으면 돈을 들여 다시 묻지 않는다.
	h.config("2", "")
	n := h.calls()
	if _, out, _ := runCmd("judge-sessions"); h.calls() != n || !strings.Contains(out, "다시 판정하지 않은 옛 판 2") {
		t.Errorf("--rejudge 없이 %d번 불렀다: %s", h.calls()-n, out)
	}
	os.Remove(filepath.Join(h.fake, "first", "s1"))
	if code, _, errb := runCmd("judge-sessions", "--rejudge", "--limit", "1"); code != 0 {
		t.Fatal(errb)
	}
	r := h.incidents("--split", "2026-12-03", "--by", "week")
	if r.Total.Unregistered != 1 || r.Total.Judged != 2 || r.Versions[1] != 1 || r.Versions[2] != 1 || r.Stale != 1 {
		t.Errorf("2판이 섞인 집계 = %+v %v", r.Total, r.Versions)
	}
	if !strings.Contains(strings.Join(r.Warnings, " "), "서로 다른 판") {
		t.Errorf("경고 = %v", r.Warnings)
	}
	if len(r.Halves) != 2 || r.Halves[0].Incidents != 0 || r.Halves[1].Incidents != 1 || r.Halves[0].Judged != 1 || r.Halves[1].Judged != 1 {
		t.Errorf("앞뒤 = %+v", r.Halves)
	}
	if len(r.Periods) != 1 || r.Periods[0].Label != "2026-11-30" || r.Periods[0].Judged != 2 {
		t.Errorf("주 = %+v", r.Periods)
	}
	if r := h.incidents("--by", "day", "--since", "2026-12-02"); len(r.Periods) != 1 || r.Periods[0].Label != "2026-12-04" || r.Total.Targets != 1 {
		t.Errorf("날 = %+v", r.Periods)
	}
}

func TestJudgeSessionsTargets(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	// 다른 도구의 기록, 말한 적 없고 경로도 모르는 세션, 그림자만 있는 세션, 응답이 없는 세션
	h.write(filepath.Join(h.home, "sessions", "other.json"), `{"transcript":"/x/transcript.jsonl"}`)
	h.session("quiet", line("q1", "2026-12-01T10:00:00.000Z", "user", "말만 함"))
	shadow := strings.Replace(hookRow("2026-12-01T10:00:00.000Z", "shade", ""), "{", `{"shadow":true,`, 1)
	h.rows(hookRow("2026-12-01T10:00:00.000Z", "other", ""), strings.Replace(hookRow("2026-12-01T10:00:00.000Z", "gone", ""), "UserPromptSubmit", "PreToolUse", 1), hookRow("2026-12-01T10:00:00.000Z", "quiet", ""), shadow)
	r := h.incidents()
	if want := (audit.Excluded{OtherTools: 1, NoPath: 1, Shadow: 1, Empty: 1}); r.Excluded != want || r.Total.Targets != 1 {
		t.Errorf("제외 = %+v 대상 %d", r.Excluded, r.Total.Targets)
	}
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	// 판정 뒤에 늘어난 세션은 다시 판정하고, 기록이 지워진 세션의 판정은 남는다.
	p := filepath.Join(h.fake, "projects", "s1.jsonl")
	b, _ := os.ReadFile(p)
	h.write(p, string(b)+line("s1-3", "2026-12-02T10:00:00.000Z", "assistant", text("더 함"))+"\n")
	n := h.calls()
	if _, _, _ = runCmd("judge-sessions"); h.calls() != n+1 {
		t.Errorf("늘어난 세션을 %d번 판정했다", h.calls()-n)
	}
	os.Remove(p)
	if r := h.incidents(); r.Total.Judged != 1 || r.Total.Targets != 1 {
		t.Errorf("기록이 지워진 뒤 = %+v", r.Total)
	}
}

func TestPrintLaunchAgent(t *testing.T) {
	h := newAuditHome(t, "")
	before := tree(t, h.home)
	code, out, _ := runCmd("judge-sessions", "--print-launchagent", "--since", "2026-11-23", "--limit", "5", "--tz", "Asia/Seoul")
	if code != 0 || !strings.Contains(out, "<string>--since</string>\n    <string>2026-11-23</string>") || !strings.Contains(out, "<string>5</string>") || !strings.Contains(out, "<string>--tz</string>\n    <string>Asia/Seoul</string>") ||
		!strings.Contains(out, "<string>"+h.home+"</string>") || tree(t, h.home) != before {
		t.Errorf("%d %s", code, out)
	}
}

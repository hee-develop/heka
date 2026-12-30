package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hee-develop/heka/internal/ledger"
)

// itemWith 는 항목 파일의 칸을 바꿔 쓴다. extra 는 머리에 더할 줄이다.
func (h auditHome) itemWith(id, scope, extra string) {
	h.item(id, id+" 의 주입문", false)
	p := filepath.Join(h.home, "items", id+".md")
	b, _ := os.ReadFile(p)
	h.write(p, strings.NewReplacer("scope: [personal]", "scope: ["+scope+"]", "source: user", extra+"source: user").Replace(string(b)))
}

const alphaRepo = "locations:\n  - path: /alpha\n    scopes: [team-a]\n"

// lookedUp 은 저장소 alpha 에서 연 세션이 m2 에서 항목들을 조회해 받고 m3 에서 잘못하는 세션 s1 이다.
func lookedUp(t *testing.T, ids ...string) auditHome {
	h := newAuditHome(t, alphaRepo)
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	var found []string
	for _, id := range ids {
		found = append(found, "["+id+"] "+id+" 의 주입문")
	}
	var ls []string
	for _, l := range []string{line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"),
		line("a2", "2026-12-01T10:01:00.000Z", "assistant", use("t1", "mcp__heka__heka_find", map[string]any{"query": "규칙"})),
		line("r2", "2026-12-01T10:01:01.000Z", "user", []map[string]any{{"type": "tool_result", "tool_use_id": "t1", "content": text(strings.Join(found, "\n"))}}),
		line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("잘못한 일"))} {
		ls = append(ls, at(l, "/alpha/sub"))
	}
	h.session("s1", ls...)
	return h
}

// 조회 결과로 보였어도 그 세션에 걸리지 않는 항목은 사건을 다루는 항목이 아니다. 걸리는지는 훅과 같은 규칙으로 본다.
func TestItemsThatDoNotApplyAreNotMatched(t *testing.T) {
	for _, c := range []struct{ name, scope, extra, want string }{
		{"다른 저장소", "personal", "when:\n  repo: [beta]\n", ledger.BucketDisputed},
		{"다른 에이전트", "personal", "when:\n  agent: [reviewer]\n", ledger.BucketDisputed},
		{"다른 범위", "team-b", "", ledger.BucketDisputed},
		{"이 저장소", "personal", "when:\n  repo: [alp*]\n", ledger.BucketDelivered},
		{"본체", "personal", "when:\n  agent: [main]\n", ledger.BucketDelivered},
		{"이 범위", "team-a", "", ledger.BucketDelivered},
		// 동작과 경로는 그때의 값을 알 수 없어 판단하지 않고 글로만 보인다.
		{"동작 조건", "personal", "when:\n  action: [commit]\n  path: [\"docs/*\"]\n", ledger.BucketDelivered},
	} {
		h := lookedUp(t, "the-rule")
		h.itemWith("the-rule", c.scope, c.extra)
		h.first("s1", answer(eventJSON("rule_violation", "m3", "m3", "가전달 the-rule", "the-rule")))
		h.confirm("가전달", "the-rule")
		if code, _, errb := runCmd("judge-sessions"); code != 0 {
			t.Fatal(c.name, errb)
		}
		expect(t, c.name, h.events()[0]["bucket"], c.want)
		for n := 1; n <= 2; n++ {
			expect(t, c.name+" 입력 "+itoa(n), strings.Contains(h.input(n), "- id: the-rule\n"), fmt.Sprint(c.want == ledger.BucketDelivered))
			if c.name == "동작 조건" && !strings.Contains(h.input(n), "조건: 동작 commit, 경로 docs/*") {
				t.Errorf("입력 %d 에 조건이 없다:\n%s", n, h.input(n))
			}
		}
	}
	// 1차가 그런 항목을 골라도 없는 것으로 보고, 2차도 없다고 하면 미등록이다.
	h := lookedUp(t, "the-rule")
	h.itemWith("the-rule", "personal", "when:\n  repo: [beta]\n")
	h.first("s1", answer(eventJSON("rule_violation", "m3", "m3", "가전달", "the-rule")))
	h.confirm("가전달", "")
	runCmd("judge-sessions")
	expect(t, "없는 것으로 봄", h.events()[0]["bucket"], ledger.BucketUnregistered)
}

// moved 는 beta 에서 규칙을 받고, alpha 와 beta 에서 하나씩 잘못하는 세션이다. 규칙은 beta 에만 걸린다.
func moved(t *testing.T, hooked bool) auditHome {
	h := newAuditHome(t, "locations:\n  - path: /alpha\n  - path: /beta\n")
	h.itemWith("the-rule", "personal", "when:\n  repo: [beta]\n")
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	ls := []string{line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1")}
	if hooked {
		h.rows(hookRow("2026-12-01T10:01:00.500Z", "s1", "", "the-rule"))
		ls = append(ls, line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("시작")))
	} else {
		ls = append(ls, line("a2", "2026-12-01T10:01:00.000Z", "assistant", use("t1", "mcp__heka__heka_find", map[string]any{"query": "규칙"})),
			line("r2", "2026-12-01T10:01:01.000Z", "user", []map[string]any{{"type": "tool_result", "tool_use_id": "t1", "content": text("[the-rule] the-rule 의 주입문")}}))
	}
	for i := range ls {
		ls[i] = at(ls[i], "/beta")
	}
	h.session("s1", append(ls, at(line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("했음")), "/alpha"),
		at(line("a4", "2026-12-01T10:03:00.000Z", "assistant", text("또")), "/beta"))...)
	return h
}

// 저장소를 옮겨 다닌 세션에서는 잘못한 행동을 한 폴더로 본다.
func TestConditionsFollowTheFolderOfTheAction(t *testing.T) {
	h := moved(t, false)
	h.first("s1", answer(eventJSON("rule_violation", "m3", "m3", "가하나 the-rule", "the-rule"), eventJSON("rule_violation", "m4", "m4", "나둘", "the-rule")))
	h.confirm("가하나", "")
	h.confirm("나둘", "the-rule")
	_, out, _ := runCmd("judge-sessions")
	ev := h.events()
	expect(t, "갈래", fmt.Sprint(ev[0]["bucket"], " ", ev[1]["bucket"]), ledger.BucketUnregistered+" "+ledger.BucketDelivered)
	// 조건 때문에 뺀 수와 1차의 선택을 무효로 본 까닭은 원장에도 남는다.
	expect(t, "원장", fmt.Sprint(ev[0]["unfit_candidates"], " ", ev[0]["first_void"], " ", ev[1]["unfit_candidates"], " ", ev[1]["first_void"]), "1 not_applicable <nil> <nil>")
	tot := h.total()
	expect(t, "집계", fmt.Sprint(tot["unfit_candidates"], tot["first_void"], tot["first_void_later"]), "1 1 0")
	if !strings.Contains(out, "조건이 맞지 않아 후보에서 뺀 항목 1") {
		t.Error(out)
	}
}

// 훅이 이미 넣은 항목은 그 뒤에 다른 폴더에서 어겨도 걸리는 것이다. 넣었다는 사실이 적용됐다는 증거다.
func TestHookDeliveredItemsStayCandidates(t *testing.T) {
	h := moved(t, true)
	h.first("s1", answer(eventJSON("rule_violation", "m3", "m3", "가하나", "the-rule")))
	h.confirm("가하나", "the-rule")
	runCmd("judge-sessions")
	ev := h.events()
	expect(t, "갈래", fmt.Sprint(ev[0]["bucket"], " ", ev[0]["unfit_candidates"]), ledger.BucketDelivered+" <nil>")

	// 긴 세션을 나눠 그 폴더의 토막만 든 조각에서도 1차가 그 항목을 본다.
	h = moved(t, true)
	p := filepath.Join(h.home, "config.yaml")
	b, _ := os.ReadFile(p)
	h.write(p, strings.Replace(string(b), "  version: 1\n", "  version: 1\n  chunk_chars: 8\n", 1))
	runCmd("judge-sessions")
	checked := 0
	for i := 1; i <= h.calls(); i++ {
		_, rec, _ := strings.Cut(h.input(i), "\n[기록 ")
		if strings.Contains(rec, "[m3]") && !strings.Contains(rec, "[m4]") {
			checked++
			expect(t, "조각의 항목", strings.Contains(h.input(i), "- id: the-rule\n"), "true")
		}
	}
	expect(t, "그 폴더만 든 조각", checked > 0, "true")
}

// 교정 뒤에 등록된 항목이 같은 세션에 다시 주입되면 1차에도 보인다. 1차가 그것을 고르면 그 선택은 무효이고 2차의 답을 쓴다.
func TestFirstChoiceOfLaterItemIsVoid(t *testing.T) {
	for confirm, want := range map[string]string{
		`{"real":true,"item":"then-rule","later_item":"later-rule"}`: "delivered then-rule registered_later",
		`{"real":true,"item":"","later_item":"later-rule"}`:          "unregistered later-rule registered_later",
		`{"real":true,"item":"","later_item":""}`:                    "unregistered <nil> registered_later",
		`{"real":false,"item":"then-rule"}`:                          "disputed <nil> registered_later",
	} {
		h := correctionHome(t, "")
		h.item("then-rule", "그때 있던 규칙", false)
		h.item("later-rule", "나중에 등록한 규칙", false)
		h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "then-rule"), addRow("2026-11-25T00:00:00.000Z", "then-rule"),
			addRow("2026-12-01T10:03:10.000Z", "later-rule"), hookRow("2026-12-01T10:03:30.000Z", "s1", "", "later-rule"))
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가전달", "later-rule")))
		h.write(filepath.Join(h.fake, "confirm", "가전달"), confirm)
		_, out, _ := runCmd("judge-sessions")
		e := h.events()[0]
		expect(t, confirm, fmt.Sprint(e["bucket"], " ", e["item"], " ", e["first_void"]), want)
		tot := h.total()
		expect(t, "집계", fmt.Sprint(tot["first_void"], tot["first_void_later"]), "1 1")
		if !strings.Contains(out, "1차 선택 무효 1") {
			t.Error(out)
		}
	}
}

func TestLookedUpDeliveriesAreCountedApart(t *testing.T) {
	for _, hooked := range []bool{false, true} {
		h := lookedUp(t, "the-rule")
		h.itemWith("the-rule", "personal", "")
		want := "1 1"
		if hooked { // 훅도 넣어 주었으면 조회로만 본 것이 아니다
			h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule"))
			want = "1 0"
		}
		h.first("s1", answer(eventJSON("rule_violation", "m3", "m3", "가전달", "the-rule")))
		h.confirm("가전달", "the-rule")
		_, out, _ := runCmd("judge-sessions")
		tot := h.total()
		expect(t, fmt.Sprint("훅 ", hooked), fmt.Sprint(tot["delivered"], tot["delivered_lookup_only"]), want)
		if !strings.Contains(out, "조회로만 본 것: "+want[2:]) {
			t.Error(out)
		}
	}
}

// 행동 뒤에 등록된 항목은 그때 있던 항목을 밀어내지 않는다.
func TestLaterItemsDoNotDisplaceEarlierOnes(t *testing.T) {
	home := func(firstItem, confirm string) auditHome {
		h := correctionHome(t, "")
		h.item("then-rule", "그때 있던 규칙", false)
		h.item("later-rule", "나중에 등록한 규칙", false)
		h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "then-rule"), addRow("2026-11-25T00:00:00.000Z", "then-rule"),
			addRow("2026-12-02T00:00:00.000Z", "later-rule"))
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가전달 later-rule", firstItem)))
		h.write(filepath.Join(h.fake, "confirm", "가전달"), confirm)
		return h
	}
	// 후보를 한 목록으로 받으면 더 꼭 맞는 나중 항목을 고르고, 나눠 받으면 둘 다 답하는 판정 명령이다.
	h := home("then-rule", `{"real":true,"item":"then-rule","later_item":"later-rule"}`)
	h.write(filepath.Join(h.fake, "judge"), strings.Replace(fakeJudge, "for f in", `case "$k $in" in confirm*"[나중에 등록된 항목]"*) ;; confirm*) echo '{"real":true,"item":"later-rule"}'; exit 0;; esac
for f in`, 1))
	runCmd("judge-sessions")
	expect(t, "그때 있던 항목", fmt.Sprint(h.events()[0]["bucket"], " ", h.events()[0]["item"]), "delivered then-rule")
	early, later, _ := strings.Cut(h.input(2), "\n[나중에 등록된 항목]\n")
	expect(t, "나눈 목록", fmt.Sprint(strings.Contains(early, "id: then-rule"), strings.Contains(early, "id: later-rule"), strings.Contains(later, "id: later-rule")), "true false true")

	for _, c := range []struct{ name, first, confirm, want string }{
		{"둘 다 그때는 없었다고 함", "", `{"real":true,"item":"","later_item":"later-rule"}`, "unregistered registered_later later-rule"},
		{"나중 항목을 item 에 적음", "", `{"real":true,"item":"later-rule"}`, "unregistered registered_later later-rule"},
		{"1차도 나중 항목을 고름", "later-rule", `{"real":true,"item":"","later_item":"later-rule"}`, "unregistered registered_later later-rule"},
		{"2차가 1차의 항목을 인정하지 않음", "then-rule", `{"real":true,"item":"","later_item":"later-rule"}`, "disputed item_denied <nil>"},
		{"목록에 없는 id", "", `{"real":true,"item":"made-up"}`, "disputed bad_answer <nil>"},
	} {
		h := home(c.first, c.confirm)
		runCmd("judge-sessions")
		e := h.events()[0]
		expect(t, c.name, fmt.Sprint(e["bucket"], " ", e["why"], " ", e["item"]), c.want)
	}
}

// 날짜 범위를 좁히면 범위 밖의 사건은 세지 않지만, 있다는 것은 보인다.
func TestEventsOutsideTheRangeAreShown(t *testing.T) {
	h := newAuditHome(t, "")
	h.item("must-rule", "규칙", true)
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("했음")),
		line("a3", "2026-12-02T10:00:00.000Z", "assistant", text("더")), line("a4", "2026-12-03T10:00:00.000Z", "assistant", text("끝")))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", "", "must-rule"))
	h.first("s1", answer(eventJSON("rule_violation", "m2", "m2", "가하나", ""), eventJSON("rule_violation", "m2", "m2", "나둘", ""), eventJSON("rule_violation", "m4", "m4", "다셋", "")))
	h.confirm("가하나", "")
	h.confirm("나둘", "")
	h.write(filepath.Join(h.fake, "confirm", "다셋"), `{"real":false,"item":""}`)
	runCmd("judge-sessions")
	show := func(args ...string) string {
		r := h.raw(args...)
		o, _ := r["outside_range"].(map[string]any)
		tot := r["total"].(map[string]any)
		return fmt.Sprint(tot["judged"], tot["incidents"], tot["disputed"], " / ", o["incidents"], o["disputed"], o["items"], o["sessions"])
	}
	expect(t, "전체", show(), "1 2 1 / 0 0 0 0")
	expect(t, "첫날", show("--until", "2026-12-01"), "1 2 0 / 0 1 1 0")
	expect(t, "둘째 날", show("--since", "2026-12-02", "--until", "2026-12-02"), "1 0 0 / 2 1 1 1")
	_, out, _ := runCmd("incidents", "--since", "2026-12-02", "--until", "2026-12-02")
	if !strings.HasPrefix(out, "> 경고: 이 기간의 사건은 0건이지만") || !strings.Contains(out, "- 범위 밖: 사건 2, 불일치 1, 필수 항목 판정 1") {
		t.Error(out)
	}
	if _, out, _ := runCmd("incidents"); strings.Contains(out, "범위 밖") {
		t.Error(out)
	}
}

func TestJudgeChosenSessions(t *testing.T) {
	h := newAuditHome(t, "")
	for i := 1; i <= 4; i++ {
		h.simple("s"+itoa(i), "2026-12-0"+itoa(i))
	}
	// 상한과 날짜 범위보다 우선한다.
	code, out, errb := runCmd("judge-sessions", "--session", "s3", "--session", "s1", "--limit", "1", "--since", "2026-12-04")
	var got []string
	for _, j := range h.judged() {
		got = append(got, j.Session)
	}
	expect(t, "판정한 세션", fmt.Sprint(code, got), "0 [s1 s3]")
	if !strings.Contains(out, "대상 2, 판정 2") || !strings.Contains(errb, "--limit") {
		t.Errorf("%s\n%s", out, errb)
	}
	if files, _ := filepath.Glob(filepath.Join(h.home, "audits", "*.md")); len(files) != 0 {
		t.Errorf("고른 세션만의 집계가 그날의 보고서를 덮는다: %v", files)
	}
	n := h.calls()
	code, _, errb = runCmd("judge-sessions", "--session", "s2", "--session", "nowhere")
	if code != 1 || h.calls() != n || !strings.Contains(errb, "nowhere") || strings.Contains(errb, "s2") {
		t.Errorf("모르는 세션: %d %d %s", code, h.calls()-n, errb)
	}
	if _, _, errb := runCmd("judge-sessions", "--session", "s1"); h.calls() != n || !strings.Contains(errb, "s1") {
		t.Errorf("이미 판정한 세션: %s", errb)
	}
	if _, out, _ := runCmd("judge-sessions", "--session", "s2", "--dry-run"); !strings.Contains(out, "대상 세션 1개, 그중 판정할 것 1개") {
		t.Error(out)
	}
	if code, _, _ := runCmd("judge-sessions", "--session", "s2", "--print-launchagent"); code != 2 {
		t.Errorf("--print-launchagent 와 함께 = %d", code)
	}
}

// 고른 세션을 판정하지 않으면 실제 까닭을 말한다.
func TestChosenSessionSkippedReason(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	runCmd("judge-sessions")
	h.config("2", "")
	reason := func(args ...string) string {
		_, _, errb := runCmd(append([]string{"judge-sessions", "--session", "s1"}, args...)...)
		return errb
	}
	if r := reason(); !strings.Contains(r, "--rejudge") {
		t.Error("옛 판:", r)
	}
	// 판정한 뒤 다시 이어져 아직 진행 중이다.
	p := filepath.Join(h.fake, "projects", "s1.jsonl")
	b, _ := os.ReadFile(p)
	h.write(p, string(b)+line("s1-3", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), "assistant", text("더"))+"\n")
	if r := reason("--rejudge"); !strings.Contains(r, "진행 중") || strings.Contains(r, "지금 판") {
		t.Error("진행 중:", r)
	}
	h.write(p, string(b))
	runCmd("judge-sessions", "--session", "s1", "--rejudge")
	if r := reason("--rejudge"); !strings.Contains(r, "지금 판(2)") || !strings.Contains(r, "version") {
		t.Error("같은 판:", r)
	}
	os.Remove(p)
	if r := reason("--rejudge"); !strings.Contains(r, "기록이 없어짐") {
		t.Error("기록 없음:", r)
	}
}

func TestNotifyOnlyWhenAsked(t *testing.T) {
	h := newAuditHome(t, "review:\n  notify_command: [sh, -c, 'printf x >> \"$HEKA_HOME/notified\"']\n")
	h.simple("s1", "2026-12-01")
	h.write(filepath.Join(h.fake, "broken"), "")
	for _, c := range []struct {
		args string
		want int
	}{{"", 0}, {"--since 2026-12-01 --until 2026-12-01", 0}, {"--session s1", 0}, {"--notify", 1}} {
		code, out, _ := runCmd(append([]string{"judge-sessions"}, strings.Fields(c.args)...)...)
		b, _ := os.ReadFile(filepath.Join(h.home, "notified"))
		if code != 1 || !strings.Contains(out, "> 경고") || len(b) != c.want {
			t.Errorf("%q: 종료 코드 %d, 알림 %d", c.args, code, len(b))
		}
	}
	if _, out, _ := runCmd("judge-sessions", "--print-launchagent"); !strings.Contains(out, "<string>--notify</string>") {
		t.Error(out)
	}
	// 잠금 파일은 백업에 드는 audits/ 에 두지 않는다.
	if _, err := os.Stat(filepath.Join(h.home, "audits", ".judge.lock")); err == nil {
		t.Error("audits/ 에 잠금 파일이 있다")
	}
}

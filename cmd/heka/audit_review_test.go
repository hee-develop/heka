package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hee-develop/heka/internal/ledger"
)

// raw 는 집계를 JSON 그대로 읽는다.
func (h auditHome) raw(args ...string) map[string]any {
	h.t.Helper()
	code, out, errb := runCmd(append([]string{"incidents", "--json"}, args...)...)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); code != 0 || err != nil {
		h.t.Fatalf("incidents: %d %v %s", code, err, errb)
	}
	return m
}

func (h auditHome) total(args ...string) map[string]any {
	return h.raw(args...)["total"].(map[string]any)
}

// events 는 원장의 마지막 세션 판정에 든 사건을 JSON 그대로 읽는다.
func (h auditHome) events() (out []map[string]any) {
	h.t.Helper()
	js := h.judged()
	if len(js) == 0 {
		h.t.Fatal("판정 줄이 없다")
	}
	b, _ := json.Marshal(js[len(js)-1].Events)
	_ = json.Unmarshal(b, &out)
	return out
}

func (h auditHome) first(session, answer string) {
	h.write(filepath.Join(h.fake, "first", session), answer)
}

func (h auditHome) confirm(word, item string) {
	h.write(filepath.Join(h.fake, "confirm", word), fmt.Sprintf(`{"real":true,"item":%q}`, item))
}

func (h auditHome) input(n int) string {
	b, _ := os.ReadFile(filepath.Join(h.fake, "inputs", itoa(n)))
	return string(b)
}

func use(id, name string, in any) []map[string]any {
	return []map[string]any{{"type": "tool_use", "id": id, "name": name, "input": in}}
}

// inMessage 는 줄을 모델의 한 메시지(message.id)에 넣는다.
func inMessage(l, id string) string {
	return strings.Replace(l, `"message":{`, `"message":{"id":"`+id+`",`, 1)
}

func at(l, cwd string) string { return strings.Replace(l, `"/nowhere"`, `"`+cwd+`"`, 1) }

// expect 는 값들을 글로 바꿔 견준다.
func expect(t *testing.T, name string, got any, want string) {
	t.Helper()
	if fmt.Sprint(got) != want {
		t.Errorf("%s = %v, 기대 %s", name, got, want)
	}
}

// 어긴 호출에서 처음 주입된 규칙은 그 호출을 막을 수 없었다. 사용자가 나중에 고쳐 줘도 "전달됐는데 위반"이 아니다.
func TestDeliveryMustPrecedeTheWrongAction(t *testing.T) {
	commit := map[string]any{"command": "git commit -m english"}
	for _, c := range []struct{ name, kind, ref, action, hook, want string }{
		{"교정", "user_correction", "m5", "m3", "2026-12-01T10:01:02.000Z", ledger.BucketNotDelivered},
		{"위반", "rule_violation", "m3", "m3", "2026-12-01T10:01:02.000Z", ledger.BucketNotDelivered},
		// 한 메시지에서 도구를 여럿 불렀다. 앞 호출의 훅이 준 글은 뒤 호출을 만들 때 아직 못 봤다.
		{"같은 메시지의 앞 호출", "user_correction", "m5", "m3", "2026-12-01T10:01:00.500Z", ledger.BucketNotDelivered},
		{"앞선 전달", "user_correction", "m5", "m3", "2026-12-01T10:00:30.000Z", ledger.BucketDelivered},
		{"행동을 못 가리킴", "user_correction", "m5", "", "2026-12-01T10:00:30.000Z", ledger.BucketTimeUnknown},
		{"없는 자리", "user_correction", "m5", "m77", "2026-12-01T10:00:30.000Z", ledger.BucketTimeUnknown},
		{"사용자의 말을 가리킴", "user_correction", "m5", "m1", "2026-12-01T10:00:30.000Z", ledger.BucketTimeUnknown},
		{"위반인데 행동이 없음", "rule_violation", "m3", "", "2026-12-01T10:00:30.000Z", ledger.BucketDelivered},
	} {
		h := newAuditHome(t, "")
		h.item("commit-rule", "커밋은 한국어로 쓴다", true)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "commit-rule"), hookRow("2026-12-01T10:00:00.500Z", "s1", ""), hookRow(c.hook, "s1", "", "commit-rule"))
		h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"),
			inMessage(line("a2", "2026-12-01T10:01:00.000Z", "assistant", use("t0", "Bash", map[string]any{"command": "git add ."})), "msg1"),
			inMessage(line("a3", "2026-12-01T10:01:01.000Z", "assistant", use("t1", "Bash", commit)), "msg1"),
			line("a4", "2026-12-01T10:02:00.000Z", "assistant", text("커밋했습니다")),
			line("u5", "2026-12-01T10:03:00.000Z", "user", "한국어로 써야지"))
		h.first("s1", fmt.Sprintf(`{"events":[{"kind":%q,"ref":%q,"action":%q,"quote":"x","description":"가전달 commit-rule","item":"commit-rule"}],"items":[]}`, c.kind, c.ref, c.action))
		h.confirm("가전달", "commit-rule")
		if code, _, errb := runCmd("judge-sessions"); code != 0 {
			t.Fatal(c.name, errb)
		}
		expect(t, c.name, h.events()[0]["bucket"], c.want)
	}
}

// correctionHome 은 m2 가 잘못이고 m3 이 교정인 세션 s1 이다.
func correctionHome(t *testing.T, extra string) auditHome {
	h := newAuditHome(t, extra)
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("했음")),
		line("u3", "2026-12-01T10:03:00.000Z", "user", "하나는 틀렸고 둘도 틀렸다"), line("a4", "2026-12-01T10:04:00.000Z", "assistant", text("고침")))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	return h
}

func eventJSON(kind, ref, action, desc, item string) string {
	return fmt.Sprintf(`{"kind":%q,"ref":%q,"action":%q,"quote":"x","description":%q,"item":%q}`, kind, ref, action, desc, item)
}

func answer(events ...string) string {
	return `{"events":[` + strings.Join(events, ",") + `],"items":[]}`
}

func TestDistinctCorrectionsInOneMessageStaySeparate(t *testing.T) {
	h := correctionHome(t, "")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", ""), eventJSON("user_correction", "m3", "m2", "나둘", ""),
		eventJSON("user_correction", "m3", "m2", "나둘", ""))) // 글자까지 같은 답은 한 건이다
	h.confirm("가하나", "")
	h.confirm("나둘", "")
	runCmd("judge-sessions")
	expect(t, "사건 수", h.total()["incidents"], "2")
}

func TestViolationAndCorrectionOfOneActionAreOneIncident(t *testing.T) {
	for _, extra := range []string{"", "  chunk_chars: 25\n"} { // 뒤의 것은 위반과 교정이 다른 조각에 든다
		h := correctionHome(t, extra)
		h.item("the-rule", "규칙", false)
		h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule"))
		h.first("s1", answer(eventJSON("rule_violation", "m2", "m2", "가전달", "the-rule"), eventJSON("user_correction", "m3", "m2", "나전달", "the-rule")))
		if extra != "" {
			// 조각마다 그 조각의 사건만 답한다.
			h.write(filepath.Join(h.fake, "judge"), strings.Replace(fakeJudge, "for f in", `[ $k = first ] && { n="$(printf '%s' "$in" | grep -A1 '^\[기록 ' | grep -o 'm[0-9]*' | head -1)"; cat "$d/at-$n" 2>/dev/null || echo '{"events":[]}'; exit 0; }
for f in`, 1))
			h.write(filepath.Join(h.fake, "at-m2"), answer(eventJSON("rule_violation", "m2", "m2", "가전달", "the-rule")))
			h.write(filepath.Join(h.fake, "at-m3"), answer(eventJSON("user_correction", "m3", "m2", "나전달", "the-rule")))
		}
		h.confirm("가전달", "the-rule")
		h.confirm("나전달", "the-rule")
		if code, _, errb := runCmd("judge-sessions"); code != 0 {
			t.Fatal(errb)
		}
		ev := h.events()
		expect(t, "사건 수", h.total()["incidents"], "1")
		expect(t, "종류", ev[0]["kind"], "user_correction")
		expect(t, "위반으로도 잡힘", ev[0]["also_violation"], "true")
	}
}

// 후보는 그때 훅이 보았을 범위에서 찾는다: 연결부의 범위와, 그 행동을 할 때의 작업 폴더의 범위.
func TestCandidateScopesFollowTheHook(t *testing.T) {
	h := newAuditHome(t, "claude_code:\n  scopes: [cc]\nlocations:\n  - path: /second\n    scopes: [second]\n")
	for id, sc := range map[string]string{"cc-rule": "cc", "second-rule": "second"} {
		h.item(id, "규칙", false)
		p := filepath.Join(h.home, "items", id+".md")
		b, _ := os.ReadFile(p)
		h.write(p, strings.Replace(string(b), "scope: [personal]", "scope: ["+sc+"]", 1))
	}
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("했음")),
		at(line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("또")), "/second"))
	h.first("s1", answer(eventJSON("rule_violation", "m2", "m2", "가하나 cc-rule second-rule", ""), eventJSON("rule_violation", "m3", "m3", "나둘 cc-rule second-rule", "")))
	h.confirm("가하나", "")
	h.confirm("나둘", "")
	runCmd("judge-sessions")
	for n, want := range map[int]string{2: "true false", 3: "true true"} {
		_, c, _ := strings.Cut(h.input(n), "[후보 항목]")
		expect(t, "후보 "+itoa(n), fmt.Sprint(strings.Contains(c, "id: cc-rule"), " ", strings.Contains(c, "id: second-rule")), want)
	}
}

func TestCandidatesAreWideAndUnregisteredIsSplit(t *testing.T) {
	h := correctionHome(t, "")
	for i := range 12 {
		h.item("rule-"+string(rune('a'+i)), "공통낱말 규칙", false)
	}
	h.item("given", "겹치는 말이 없는 글", false)
	h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "given"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 공통낱말", "")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	_, c, _ := strings.Cut(h.input(2), "[후보 항목]")
	expect(t, "후보 수", strings.Count(c, "- id: "), "13")
	tot := h.total()
	expect(t, "미등록", fmt.Sprint(tot["unregistered"], tot["unregistered_no_candidate"], tot["unregistered_none_matched"]), "1 0 1")

	h = correctionHome(t, "")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", "")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	tot = h.total()
	expect(t, "후보가 없는 미등록", fmt.Sprint(tot["unregistered"], tot["unregistered_no_candidate"], tot["unregistered_none_matched"]), "1 1 0")
}

func TestUnreadableTranscriptIsNotSilentZero(t *testing.T) {
	bad := func(name string, h auditHome, targets string) {
		t.Helper()
		code, out, _ := runCmd("judge-sessions")
		tot := h.total()
		if code == 0 || !strings.Contains(out, "> 경고") {
			t.Errorf("%s: 종료 코드 %d\n%s", name, code, out)
		}
		expect(t, name, fmt.Sprint(tot["targets"], tot["unreadable"]), targets)
	}
	// 형식이 바뀌어 아는 줄이 하나도 없다.
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	p := filepath.Join(h.fake, "projects", "s1.jsonl")
	b, _ := os.ReadFile(p)
	h.write(p, strings.ReplaceAll(string(b), `"uuid"`, `"id2"`))
	bad("형식 바뀜", h, "1 1")
	// 읽을 수 있는 것이 섞여 있어 커버리지는 기준을 넘지만, 못 읽은 것은 드러난다.
	h = newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	h.simple("s2", "2026-12-02")
	h.simple("s3", "2026-12-03")
	os.Remove(filepath.Join(h.fake, "projects", "s3.jsonl"))
	bad("지워짐", h, "3 1")
	// 이미 알린 읽기 실패로 매번 실패하지는 않는다. 집계에는 계속 남는다.
	if code, out, _ := runCmd("judge-sessions"); code != 0 || !strings.Contains(out, "읽지 못한") {
		t.Errorf("둘째 실행 = %d\n%s", code, out)
	}
	// 도구를 부른 줄이 원장에 있는데 기록에는 에이전트의 줄이 없다.
	h = newAuditHome(t, "")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "말"))
	h.rows(strings.Replace(hookRow("2026-12-01T10:00:00.500Z", "s1", ""), "UserPromptSubmit", "PreToolUse", 1))
	bad("에이전트의 줄만 모름", h, "1 1")
	// 열기만 하고 말하지 않은 세션은 기록이 없는 것이 당연하다.
	h = newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	h.write(filepath.Join(h.home, "sessions", "opened.json"), `{"transcript":"/gone/opened.jsonl"}`)
	h.rows(strings.Replace(hookRow("2026-12-01T10:00:00.500Z", "opened", ""), "UserPromptSubmit", "SessionStart", 1))
	code, _, _ := runCmd("judge-sessions")
	expect(t, "말하지 않은 세션", fmt.Sprint(code, h.total()["targets"], h.raw()["excluded"].(map[string]any)["no_talk"]), "0 1 1")
}

// 판정 명령이 AI 도구를 띄워 heka 훅이 돌아도, 그 세션은 다시 판정 대상이 되지 않는다.
func TestJudgeCommandRunsAreNotTargets(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	h.write(filepath.Join(h.fake, "judge"), "#!/bin/sh\nd=\"$(dirname \"$0\")\"\nprintf '%s' \"$HEKA_SHADOW\" > \"$d/shadow\"\npwd > \"$d/cwd\"\necho '{\"events\":[]}'\n")
	runCmd("judge-sessions")
	shadow, _ := os.ReadFile(filepath.Join(h.fake, "shadow"))
	b, _ := os.ReadFile(filepath.Join(h.fake, "cwd"))
	cwd := strings.TrimSpace(string(b))
	expect(t, "HEKA_SHADOW", string(shadow), "1")
	expect(t, "작업 폴더", filepath.Base(cwd), "heka-judge-cwd")

	talk := func(id, cwd string) {
		p := h.session(id, at(line(id+"1", "2026-12-01T10:00:00.000Z", "user", "판정해"), cwd), at(line(id+"2", "2026-12-01T10:01:00.000Z", "assistant", text("{}")), cwd))
		if code, _, errb := runCmdIn(fmt.Sprintf(`{"hook_event_name":"UserPromptSubmit","session_id":%q,"transcript_path":%q,"cwd":%q,"prompt":"판정해"}`, id, p, cwd), "hook"); code != 0 {
			t.Fatal(errb)
		}
	}
	t.Setenv("HEKA_SHADOW", string(shadow))
	talk("j1", "/elsewhere")
	os.Unsetenv("HEKA_SHADOW") // 판정 명령이 환경 변수를 지우고 띄워도 작업 폴더로 가린다
	talk("j2", cwd)
	expect(t, "대상", h.total()["targets"], "1")
}

func TestItemChangedAfterDeliveryIsMarked(t *testing.T) {
	h := correctionHome(t, "")
	h.item("the-rule", "규칙", false)
	h.rows(strings.Replace(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule"), `"hash":""`, `"hash":"0123456789abcdef"`, 1))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가전달", "the-rule")))
	h.confirm("가전달", "the-rule")
	runCmd("judge-sessions")
	expect(t, "표시", h.events()[0]["item_changed"], "true")
	tot := h.total()
	expect(t, "집계", fmt.Sprint(tot["delivered"], tot["delivered_changed"]), "1 1")
}

// 이어진 세션은 앞 세션의 메시지를 같은 uuid 로 갖는다. 앞 세션에서 받은 항목은 이어진 세션의 그 메시지에도 전달된 것이다.
// 함께 가진 사건은 늦게 판정한 세션의 것을 세므로, 받지 않은 세션이 늦게 판정될 때 이어받지 못하면 갈래가 바뀐다.
func TestSharedMessagesUseBothSessionsLedger(t *testing.T) {
	for name, last := range map[string]string{"받은 세션이 나중": "2026-12-03T10:01:00.000Z", "이어진 세션이 나중": "2026-12-01T10:05:30.000Z"} {
		h := newAuditHome(t, "")
		h.item("the-rule", "규칙", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "the-rule"), hookRow("2026-12-01T10:00:00.500Z", "s1", "", "the-rule"), hookRow("2026-12-01T10:05:00.000Z", "s2", ""))
		base := []string{line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 sx"), line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("어김"))}
		h.session("s1", append(base[:2:2], line("a9", last, "assistant", text("더")))...)
		h.session("s2", append(base[:2:2], line("a3", "2026-12-01T10:06:00.000Z", "assistant", text("이어서")))...)
		h.first("sx", answer(eventJSON("rule_violation", "m2", "m2", "가전달 the-rule", "the-rule"), eventJSON("rule_violation", "m2", "m2", "나없음", "")))
		h.confirm("가전달", "the-rule")
		h.confirm("나없음", "")
		runCmd("judge-sessions")
		tot := h.total()
		expect(t, name, fmt.Sprint(tot["judged"], tot["incidents"], tot["delivered"], tot["not_delivered"], tot["unregistered"]), "2 2 1 0 1")
		for _, j := range h.judged() {
			if b := j.Events[0].Bucket; b != ledger.BucketDelivered {
				t.Errorf("%s: %s 의 갈래 = %s", name, j.Session, b)
			}
		}
	}
}

func TestFailureAfterSuccessIsNotPending(t *testing.T) {
	h := newAuditHome(t, "")
	h.simple("s1", "2026-12-01")
	h.item("any-rule", "글", false)
	h.commit("2026-11-25T00:00:00Z") // 이력이 없다는 경고와 섞이지 않게 한다
	runCmd("judge-sessions")
	h.rows(`{"ts":"2026-12-05T00:00:00.000Z","event":"session_judge","moment":"judge-sessions","session_judge":{"session":"s1","version":1,"failed":"timeout"}}`)
	r := h.raw()
	expect(t, "실패", fmt.Sprint(r["total"].(map[string]any)["failed"], r["warnings"]), "0 []")
}

func TestPeriodsUseLocalDaysWithActivity(t *testing.T) {
	h := newAuditHome(t, "")
	local := time.Local
	t.Cleanup(func() { time.Local = local })
	time.Local = time.FixedZone("KST", 9*3600)
	// 현지 시각으로 12월 3일 0시 30분에 시작해 12월 5일에 이어진다. 4일에는 활동이 없다.
	h.session("s1", line("u1", "2026-12-02T15:30:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-02T15:31:00.000Z", "assistant", text("했음")),
		line("a3", "2026-12-05T03:00:00.000Z", "assistant", text("더")))
	h.rows(hookRow("2026-12-02T15:30:00.500Z", "s1", ""))
	h.first("s1", answer(eventJSON("rule_violation", "m2", "m2", "가하나", "")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	labels := func(args ...string) string {
		var s []string
		r := h.raw(args...)
		for _, k := range []string{"periods", "halves"} {
			list, _ := r[k].([]any)
			for _, p := range list {
				m := p.(map[string]any)
				s = append(s, fmt.Sprint(m["label"], "/", m["targets"], "/", m["incidents"]))
			}
		}
		return strings.Join(s, " ")
	}
	expect(t, "날마다", labels("--by", "day"), "2026-12-03/1/1 2026-12-05/1/0")
	expect(t, "앞뒤", labels("--split", "2026-12-03"), "2026-12-03 앞/0/0 2026-12-03 부터/1/1")
	expect(t, "UTC", labels("--by", "day", "--tz", "UTC"), "2026-12-02/1/1 2026-12-05/1/0")
	expect(t, "활동이 없는 기간", h.total("--since", "2026-12-04", "--until", "2026-12-04")["targets"], "0")
	if _, out, _ := runCmd("incidents"); !strings.Contains(out, "KST") {
		t.Errorf("머리에 시간대가 없다: %s", out)
	}
}

// 위반은 드러난 자리가 곧 잘못한 행동이다. 1차가 행동 칸을 비워도 갈래를 정할 수 있다.
func TestViolationWithoutActionUsesItsPlace(t *testing.T) {
	h := correctionHome(t, "")
	h.item("the-rule", "규칙", false)
	h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule"))
	h.first("s1", answer(eventJSON("rule_violation", "m2", "", "가전달", "the-rule"), eventJSON("user_correction", "m3", "", "나전달", "the-rule")))
	h.confirm("가전달", "the-rule")
	h.confirm("나전달", "the-rule")
	runCmd("judge-sessions")
	ev := h.events()
	expect(t, "위반", fmt.Sprint(ev[0]["bucket"], " ", ev[0]["action"]), ledger.BucketDelivered+" a2")
	expect(t, "교정", ev[1]["bucket"], ledger.BucketTimeUnknown)
}

func TestReportCountsMissedDeliveriesAndUnmergedPairs(t *testing.T) {
	// 1차가 보고도 "없음"이라 한 전달된 항목을 2차가 골랐다. 갈래는 불일치 그대로다.
	h := correctionHome(t, "")
	h.item("the-rule", "규칙", false)
	h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가전달", "")))
	h.confirm("가전달", "the-rule")
	runCmd("judge-sessions")
	tot := h.total()
	expect(t, "놓친 전달", fmt.Sprint(tot["disputed"], tot["disputed_first_missed"], tot["incidents"]), "1 1 0")

	// 같은 행동의 교정에 항목이 없어 위반과 합쳐지지 않는다.
	h = correctionHome(t, "")
	h.item("the-rule", "규칙", false)
	h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule"))
	h.first("s1", answer(eventJSON("rule_violation", "m2", "m2", "가전달", "the-rule"), eventJSON("user_correction", "m3", "m2", "나없음", "")))
	h.confirm("가전달", "the-rule")
	h.confirm("나없음", "")
	runCmd("judge-sessions")
	tot = h.total()
	expect(t, "함께 있는 수", fmt.Sprint(tot["incidents"], tot["same_action_unmerged"]), "2 1")
}

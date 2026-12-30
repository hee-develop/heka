package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
)

// byModel 은 줄에 그 메시지를 쓴 모델의 이름을 넣는다.
func byModel(l, model string) string {
	return strings.Replace(l, `"message":{`, `"message":{"model":"`+model+`",`, 1)
}

// queued 는 에이전트가 일하는 동안 사용자가 보낸 말의 줄이다. 시각은 보낸 때이고, 자리는 에이전트에게 보인 곳이다.
func queued(uuid, ts, said string) string {
	b, _ := json.Marshal(map[string]any{"type": "attachment", "uuid": uuid, "timestamp": ts, "cwd": "/nowhere",
		"attachment": map[string]any{"type": "queued_command", "commandMode": "prompt", "prompt": said, "origin": map[string]any{"kind": "human"}}})
	return string(b)
}

// has 는 입력에 글들이 있는지 본다.
func has(t *testing.T, name, in string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(in, w) {
			t.Errorf("%s 에 %q 가 없다:\n%s", name, w, in)
		}
	}
}

// 발언, 행동, 전달, 등록의 시각이 1차와 2차의 입력에 같은 형식으로 들어간다.
func TestInputsCarryTimes(t *testing.T) {
	h := correctionHome(t, "")
	h.item("the-rule", "규칙", false)
	h.item("other-rule", "딴 규칙", false)
	h.item("late-rule", "나중 규칙", false)
	h.rows(addRow("2026-11-25T01:02:03.000Z", "the-rule"), addRow("2026-12-03T01:02:03.000Z", "late-rule"),
		hookRow("2026-12-01T10:01:30.000Z", "s1", "", "the-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 other-rule late-rule", "")))
	h.confirm("가하나", "")
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	has(t, "1차", h.input(1), "[m1] 사용자 2026-12-01 10:00:00\n", "[m2] 에이전트 2026-12-01 10:01:00\n",
		"- id: the-rule\n  필수: 아니오\n  등록: 2026-11-25 01:02:03\n  전달: 2026-12-01 10:01:30 (m3 부터)\n")
	has(t, "2차", h.input(2), "자리: m3 (2026-12-01 10:03:00)\n", "잘못한 행동: m2 (2026-12-01 10:01:00)\n", "[m3] 사용자 2026-12-01 10:03:00\n",
		"- id: the-rule\n  등록: 2026-11-25 01:02:03\n  전달: 2026-12-01 10:01:30 (m3 부터)\n",
		"- id: other-rule\n  등록: 모름\n  전달: 이 세션에 없음\n",
		"- id: late-rule\n  등록: 2026-12-03 01:02:03\n  전달: 이 세션에 없음\n",
		"행동보다 뒤에 나온 사용자의 말은 그 행동을 정당화하지 않는다", "앞뒤는 붙은 시각으로만 판단한다")
}

// 전달된 항목은 전달된 순서로 놓는다. 마지막 토막보다 늦은 전달을 "처음부터"로 적지 않는다.
func TestDeliveriesAreInTimeOrder(t *testing.T) {
	h := correctionHome(t, "")
	for _, id := range []string{"a-rule", "b-rule", "c-rule"} {
		h.item(id, "규칙", false)
	}
	h.rows(hookRow("2026-12-01T10:04:30.000Z", "s1", "", "a-rule"), hookRow("2026-12-01T10:02:00.000Z", "s1", "", "b-rule"), hookRow("2026-12-01T09:59:00.000Z", "s1", "", "c-rule"))
	runCmd("judge-sessions")
	var got []string
	for _, m := range regexp.MustCompile(`(?s)- id: (\S+)\n.*?전달: \S+ \S+ \((.*?)\)`).FindAllStringSubmatch(h.input(1), -1) {
		got = append(got, m[1]+"="+m[2])
	}
	expect(t, "순서", strings.Join(got, ", "), "c-rule=처음부터, b-rule=m3 부터, a-rule=마지막 토막 뒤")
}

// 긴 세션을 나눠도, 한 토막을 나눠도, 앞 조각의 끝을 붙여도 토막마다 시각이 있다.
func TestChunksKeepTimes(t *testing.T) {
	h := newAuditHome(t, "  chunk_chars: 400\n")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-01T10:01:00.000Z", "assistant", text(strings.Repeat("가나다라", 250))),
		line("u3", "2026-12-01T10:02:00.000Z", "user", "짧은 말"), line("a4", "2026-12-01T10:03:00.000Z", "assistant", text(strings.Repeat("마바사아", 95))))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	heads, tails := 0, 0
	for i := 1; i <= h.calls(); i++ {
		_, body, _ := strings.Cut(h.input(i), "[전달된 항목]\n(없음)")
		tails += strings.Count(body, "[앞 조각의 끝]")
		for _, l := range regexp.MustCompile(`(?m)^\[m\d+\] .*$`).FindAllString(body, -1) {
			heads++
			if !regexp.MustCompile(`^\[m(\d)\] \S+ 2026-12-01 10:0\d:00( \(한 토막의 \d/\d\))?$`).MatchString(l) {
				t.Errorf("입력 %d 의 토막에 시각이 없다: %s", i, l)
			}
		}
	}
	if h.calls() < 4 || heads < 6 || tails == 0 {
		t.Errorf("조각 %d, 토막 %d, 앞 조각의 끝 %d", h.calls(), heads, tails)
	}
}

// 일하는 동안 보낸 말은 보낸 시각이 행동보다 앞서도 에이전트는 그 행동을 한 뒤에야 보았다. 보인 때로 적어야 행동을 정당화하지 않는다.
func TestQueuedMessageTakesTheTimeItWasSeen(t *testing.T) {
	h := newAuditHome(t, "")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"),
		line("a2", "2026-12-01T10:00:30.000Z", "assistant", text("이렇게 하겠습니다")),
		line("a3", "2026-12-01T10:02:00.000Z", "assistant", use("t1", "Bash", map[string]any{"command": "make"})),
		line("r2", "2026-12-01T10:05:00.000Z", "user", []map[string]any{{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}}),
		queued("q4", "2026-12-01T10:01:00.000Z", "그렇게 하지 마"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	h.first("s1", answer(eventJSON("user_correction", "m4", "m2", "가하나", "")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	for n := 1; n <= 2; n++ {
		has(t, itoa(n)+"차", h.input(n), "[m3] 도구 호출 2026-12-01 10:02:00\n", "[m4] 사용자 2026-12-01 10:05:00 (보낸 때는 2026-12-01 10:01:00)\n그렇게 하지 마\n")
	}
}

// 입력의 머리에 본체의 모델, 에이전트, 저장소가 있다. 2차에는 잘못한 행동을 할 때의 것을 적고, 읽을 수 없으면 "모름"이다.
func TestInputsNameTheSessionFacts(t *testing.T) {
	h := newAuditHome(t, "locations:\n  - path: /alpha\n  - path: /beta\n")
	h.session("s1", at(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), "/alpha"),
		at(byModel(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), "model-one"), "/alpha"),
		at(byModel(line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("API 오류")), "<synthetic>"), "/alpha"),
		at(byModel(line("a4", "2026-12-01T10:03:00.000Z", "assistant", text("둘")), "model-two"), "/beta"),
		at(line("a5", "2026-12-01T10:04:00.000Z", "assistant", text("셋")), "/nowhere"),
		at(line("u6", "2026-12-01T10:05:00.000Z", "user", "틀렸다"), "/beta"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	var evs []string
	for i, act := range []string{"m2", "m3", "m4", "m5", ""} {
		w := "사건" + itoa(i)
		evs = append(evs, eventJSON("user_correction", "m6", act, w, ""))
		h.confirm(w, "")
	}
	h.first("s1", answer(evs...))
	if code, _, errb := runCmd("judge-sessions"); code != 0 {
		t.Fatal(errb)
	}
	has(t, "1차", h.input(1), "[세션 정보]\n저장소: alpha, beta\n에이전트: main\n모델: model-one, model-two(m4 부터)\n", "짐작하지 않는다")
	for i, want := range []string{"저장소: alpha\n에이전트: main\n모델: model-one", "저장소: alpha\n에이전트: main\n모델: 모름", "저장소: beta\n에이전트: main\n모델: model-two",
		"저장소: 모름\n에이전트: main\n모델: 모름", "저장소: beta\n에이전트: main\n모델: 모름"} {
		note := "(잘못한 행동을 할 때)"
		if i == 4 {
			note = "(사건이 드러날 때. 잘못한 행동은 모름)"
		}
		has(t, "2차 "+itoa(i), h.input(i+2), "[세션 정보] "+note+"\n"+want+"\n", "짐작하지 않는다")
	}
}

// 행동을 가리키지 못했어도 그때까지 모델이 하나뿐이면 그 모델이다.
func TestOnlyModelIsKnownWithoutTheAction(t *testing.T) {
	h := correctionHome(t, "")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), byModel(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("했음")), "model-one"),
		line("u3", "2026-12-01T10:03:00.000Z", "user", "틀렸다"), byModel(line("a4", "2026-12-01T10:04:00.000Z", "assistant", text("고침")), "model-two"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "", "가하나", "")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	has(t, "2차", h.input(2), "모델: model-one\n")
}

// 불일치의 까닭은 코드가 정한 값으로 원장에 남고 집계에서 나뉜다. 갈래는 그대로 불일치다.
func TestDisputesAreSplitByReason(t *testing.T) {
	for _, c := range []struct{ name, kind, confirm, why, scope, text string }{
		{"모델", "rule_violation", `{"real":true,"item":"","not_applied":[{"id":"the-rule","why":"model"}]}`, "not_applicable", "model", "적용 대상이 아니라고 봄 1(모델 1)"},
		{"위반이 아니라고도 함", "rule_violation", `{"real":false,"item":"","not_applied":[{"id":"the-rule","why":"agent"}]}`, "not_applicable", "agent", "적용 대상이 아니라고 봄 1(역할 1)"},
		{"모르는 사유", "rule_violation", `{"real":true,"item":"","not_applied":[{"id":"the-rule","why":"기분"}]}`, "not_applicable", "other", "적용 대상이 아니라고 봄 1(그 밖 1)"},
		{"다른 항목의 사유", "rule_violation", `{"real":true,"item":"","not_applied":[{"id":"other-rule","why":"model"}]}`, "item_denied", "<nil>", "다루지 않는다고 봄 1"},
		{"꼴이 다른 사유", "rule_violation", `{"real":true,"item":"","not_applied":"the-rule"}`, "item_denied", "<nil>", "다루지 않는다고 봄 1"},
		{"사유 없음", "rule_violation", `{"real":true,"item":""}`, "item_denied", "<nil>", "다루지 않는다고 봄 1"},
		{"사건이 아님", "rule_violation", `{"real":false,"item":""}`, "not_real", "<nil>", "사건이 아니라고 봄 1"},
		{"교정이 아님", "user_correction", `{"real":false,"item":"","not_applied":[{"id":"the-rule","why":"model"}]}`, "not_real", "<nil>", "사건이 아니라고 봄 1"},
		{"다른 항목", "rule_violation", `{"real":true,"item":"other-rule"}`, "other_item", "<nil>", "다른 항목을 고름 1"},
		{"목록에 없는 id", "rule_violation", `{"real":true,"item":"made-up"}`, "bad_answer", "<nil>", "확인할 수 없는 답 1"},
		// 까닭이 겹치면 2차가 무엇을 골랐는지가 먼저다.
		{"다른 항목과 사유", "rule_violation", `{"real":true,"item":"other-rule","not_applied":[{"id":"the-rule","why":"model"}]}`, "other_item", "<nil>", "다른 항목을 고름 1"},
		{"목록에 없는 id 와 사유", "rule_violation", `{"real":true,"item":"made-up","not_applied":[{"id":"the-rule","why":"model"}]}`, "bad_answer", "<nil>", "확인할 수 없는 답 1"},
		{"사건이 아닌데 목록에 없는 id", "rule_violation", `{"real":false,"item":"made-up"}`, "bad_answer", "<nil>", "확인할 수 없는 답 1"},
	} {
		h := correctionHome(t, "")
		h.item("the-rule", "규칙", false)
		h.item("other-rule", "딴 규칙", false)
		h.rows(hookRow("2026-12-01T10:00:00.600Z", "s1", "", "the-rule", "other-rule"))
		ref := map[string]string{"rule_violation": "m2", "user_correction": "m3"}[c.kind]
		h.first("s1", answer(eventJSON(c.kind, ref, "m2", "가하나", "the-rule")))
		h.write(filepath.Join(h.fake, "confirm", "가하나"), c.confirm)
		_, out, _ := runCmd("judge-sessions")
		e := h.events()[0]
		expect(t, c.name, fmt.Sprint(e["bucket"], " ", e["why"], " ", e["not_applied"]), ledger.BucketDisputed+" "+c.why+" "+c.scope)
		tot := h.total()
		by, _ := tot["disputed_by"].(map[string]any)
		expect(t, c.name+" 집계", fmt.Sprint(tot["disputed"], " ", by[c.why]), "1 1")
		if c.scope != "<nil>" {
			sc, _ := tot["disputed_not_applicable_by"].(map[string]any)
			expect(t, c.name+" 집계의 사유", sc[c.scope], "1")
		}
		has(t, c.name+" 보고서", out, "불일치의 까닭: "+c.text)
	}
}

// 사유 칸이 없던 때의 줄도 센다.
func TestOldDisputesHaveNoReason(t *testing.T) {
	h := correctionHome(t, "")
	b, _ := json.Marshal(ledger.Row{TS: "2026-12-04T00:00:00.000Z", Event: ledger.SessionJudgeEvent, SessJudge: &ledger.SessionJudge{Session: "s1", Version: 1,
		Start: "2026-12-01T10:00:00.000Z", End: "2026-12-01T10:04:00.000Z", Events: []ledger.JudgedEvent{{TS: "2026-12-01T10:01:00.000Z", Bucket: ledger.BucketDisputed}}}})
	h.rows(string(b))
	_, out, _ := runCmd("incidents")
	has(t, "보고서", out, "불일치의 까닭: 까닭이 적히지 않음 1")
}

// 사유의 값은 지시문과 코드가 같아야 한다.
func TestConfirmInstructionListsReasons(t *testing.T) {
	b, _ := os.ReadFile("../../config.example.yaml")
	for name, s := range map[string]string{"기본 지시문": config.DefaultSessionJudgeConfirmInstruction, "예시 설정": string(b)} {
		has(t, name, s, `"why":"model|agent|repo|action|path|other"`)
	}
}

// lateHome 은 m2 를 하고, 10:01 에 보낸 교정이 m3(10:02 시작)이 끝난 10:05 에 m4 로 보인 세션이다.
func lateHome(t *testing.T, extra string) auditHome {
	h := newAuditHome(t, extra)
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), line("a2", "2026-12-01T10:00:30.000Z", "assistant", text("하겠습니다")),
		line("a3", "2026-12-01T10:02:00.000Z", "assistant", use("t1", "Bash", map[string]any{"command": "make"})),
		line("r3", "2026-12-01T10:05:00.000Z", "user", []map[string]any{{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}}),
		queued("q4", "2026-12-01T10:01:00.000Z", "그렇게 하지 마"), line("a5", "2026-12-01T10:06:00.000Z", "assistant", text("고침")))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	return h
}

// 보내기 전에 없던 행동은 그 교정이 고친 잘못일 수 없다.
func TestCorrectionCannotTargetALaterAction(t *testing.T) {
	for _, c := range []struct{ name, kind, ref, act, want string }{
		{"보낸 뒤 시작한 행동", "user_correction", "m4", "m3", "time_unknown no_action true"},
		{"보내기 전의 행동", "user_correction", "m4", "m2", "not_delivered <nil> <nil>"},
		{"위반은 그대로", "rule_violation", "m3", "m3", "delivered <nil> <nil>"},
	} {
		h := lateHome(t, "")
		h.item("the-rule", "규칙", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "the-rule"), hookRow("2026-12-01T10:01:30.000Z", "s1", "", "the-rule"))
		h.first("s1", answer(eventJSON(c.kind, c.ref, c.act, "가하나", "the-rule")))
		h.confirm("가하나", "the-rule")
		_, out, _ := runCmd("judge-sessions")
		e := h.events()[0]
		expect(t, c.name, fmt.Sprint(e["bucket"], " ", e["why"], " ", e["late_action"]), c.want)
		n := "0"
		if c.act == "m3" && c.kind == "user_correction" {
			n = "1"
			expect(t, "행동을 적지 않음", e["action"], "<nil>")
			has(t, "2차", h.input(2), "잘못한 행동: 모름\n")
		}
		expect(t, c.name+" 집계", h.total()["late_action"], n)
		has(t, c.name+" 보고서", out, "보낸 뒤에 시작한 행동을 가리켜 무효로 한 것 "+n)
	}
}

// 행동을 모르면 후보도 교정이 보인 때로 나눈다. 입력에 적힌 시각과 같아야 한다.
func TestUnknownActionSplitsCandidatesWhenSeen(t *testing.T) {
	h := lateHome(t, "")
	h.item("mid-rule", "규칙", false)
	h.rows(addRow("2026-12-01T10:03:00.000Z", "mid-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m4", "", "가하나 mid-rule", "")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	then, _, _ := strings.Cut(h.input(2), "\n[나중에 등록된 항목]\n")
	has(t, "그때 있던 후보", then, "- id: mid-rule\n")
}

// 조각의 끝이 일하는 동안 보낸 말이면, 그 말이 보일 때까지 전달된 항목이 그 조각에 든다.
func TestChunkEndsWhenItsLastMessageWasSeen(t *testing.T) {
	h := lateHome(t, "  chunk_chars: 8\n")
	h.item("the-rule", "규칙", false)
	h.rows(hookRow("2026-12-01T10:03:00.000Z", "s1", "", "the-rule"))
	runCmd("judge-sessions")
	checked := 0
	for i := 1; i <= h.calls(); i++ {
		if _, rec, _ := strings.Cut(h.input(i), "\n[기록 "); strings.Contains(rec, "[m4]") {
			checked++
			has(t, "m4 의 조각", h.input(i), "- id: the-rule\n")
		}
	}
	expect(t, "본 조각", checked > 0, "true")
}

// 기록에 없는 자리나 모르는 종류를 적은 답도 까닭이 남는다.
func TestBadRefIsRecorded(t *testing.T) {
	for _, ev := range []string{eventJSON("rule_violation", "m99", "m99", "가하나", ""), eventJSON("모르는종류", "m2", "m2", "가하나", "")} {
		h := correctionHome(t, "")
		h.first("s1", answer(ev))
		_, out, _ := runCmd("judge-sessions")
		expect(t, "까닭", fmt.Sprint(h.events()[0]["bucket"], " ", h.events()[0]["why"]), "disputed bad_ref")
		has(t, "보고서", out, "불일치의 까닭: 기록에 없는 자리나 모르는 종류 1")
	}
}

// 늦게 전달된 규칙의 위반도 1차가 적어야 "있는데 전달 안 됨"을 셀 수 있다.
func TestFirstInstructionKeepsUndeliveredViolations(t *testing.T) {
	b, _ := os.ReadFile("../../config.example.yaml")
	for name, s := range map[string]string{"기본 지시문": config.DefaultSessionJudgeInstruction, "예시 설정": string(b)} {
		has(t, name, s, "어긴 뒤에야 전달된 항목이어도 그 행동이 항목을 어겼으면 사건으로 적는다", "전달이 먼저였는지는 코드가 따진다")
		if strings.Contains(s, "잘잘못을 바꾸지 않는다") {
			t.Error(name, "에 모호한 문장이 남아 있다")
		}
	}
}

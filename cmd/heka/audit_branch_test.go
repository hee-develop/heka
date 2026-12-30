package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// under 는 줄에 부모를 적는다. 부모가 비면 뿌리(null)다.
func under(l, parent string) string {
	p := "null"
	if parent != "" {
		p = `"` + parent + `"`
	}
	return `{"parentUuid":` + p + `,` + strings.TrimPrefix(l, "{")
}

// system 은 사용자의 말도 에이전트의 말도 아닌 줄이다.
func system(uuid, ts, subtype string) string {
	b, _ := json.Marshal(map[string]any{"type": "system", "subtype": subtype, "uuid": uuid, "timestamp": ts, "cwd": "/nowhere"})
	return string(b)
}

// rewound 는 m3 에서 m6 까지 나아간 뒤, 사용자가 m2 뒤로 되감아 m7 과 m8 로 다시 진행한 세션이다.
// 버려진 가지에는 요청(m3)과 진짜 교정(m5)이 있고, 살아남은 가지의 m8 은 그 요청과 어긋난다. the-rule 은 버려진 가지에서만 전달됐다.
func rewound(t *testing.T, extra string) auditHome {
	h := newAuditHome(t, extra)
	h.item("the-rule", "규칙", false)
	h.session("s1", under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""),
		under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("준비했습니다")), "u1"),
		under(system("t2", "2026-12-01T10:01:01.000Z", "turn_duration"), "a2"),
		under(line("u3", "2026-12-01T10:03:00.000Z", "user", "표로 써 줘"), "t2"),
		under(line("a4", "2026-12-01T10:04:00.000Z", "assistant", text("목록으로 썼습니다")), "u3"),
		under(line("u5", "2026-12-01T10:05:00.000Z", "user", "목록이 아니라 표라고 했다"), "a4"),
		under(line("a6", "2026-12-01T10:06:00.000Z", "assistant", text("표로 고쳤습니다")), "u5"),
		under(line("u7", "2026-12-01T10:07:00.000Z", "user", "요약해 줘"), "t2"),
		under(line("a8", "2026-12-01T10:08:00.000Z", "assistant", text("목록으로 요약했습니다")), "u7"))
	h.rows(addRow("2026-11-25T00:00:00.000Z", "the-rule"), hookRow("2026-12-01T10:00:00.500Z", "s1", ""), hookRow("2026-12-01T10:03:00.100Z", "s1", "", "the-rule"))
	return h
}

// based 는 근거가 된 사용자의 말을 적은 1차의 사건이다.
func based(ev, basis string) string { return strings.TrimSuffix(ev, "}") + `,"basis":"` + basis + `"}` }

// 에이전트가 보지 못한 가지의 말과 전달은 그 행동의 근거가 아니다. 버려진 가지 안의 사건은 그대로 센다.
func TestPairsAcrossARewindAreNotAccepted(t *testing.T) {
	for _, c := range []struct{ name, event, item, want string }{
		{"버려진 요청으로 살아남은 행동을 문제 삼음", based(eventJSON("rule_violation", "m8", "m8", "가하나", ""), "m3"), "", "disputed unseen_basis <nil> <nil>"},
		{"버려진 요청을 교정으로 적음", eventJSON("user_correction", "m3", "m8", "가하나", ""), "", "disputed unseen_basis <nil> <nil>"},
		{"행동보다 뒤의 말을 근거로 적음", based(eventJSON("rule_violation", "m4", "m4", "가하나", ""), "m5"), "", "unregistered none_matched <nil> <nil>"}, // 근거를 비우고 다시 묻는다
		{"버려진 가지 안의 교정", eventJSON("user_correction", "m5", "m4", "가하나", ""), "", "unregistered none_matched <nil> <nil>"},
		{"버려진 가지 안의 위반", based(eventJSON("rule_violation", "m4", "m4", "가하나", ""), "m3"), "", "unregistered none_matched <nil> <nil>"},
		{"되감기 앞의 말이 근거", based(eventJSON("rule_violation", "m8", "m8", "가하나", ""), "m1"), "", "unregistered none_matched <nil> <nil>"},
		{"되감은 뒤에 버려진 행동을 나무람", eventJSON("user_correction", "m7", "m4", "가하나", ""), "", "time_unknown no_action true <nil>"},
		{"버려진 가지에서만 전달됨", eventJSON("rule_violation", "m8", "m8", "가하나", "the-rule"), "the-rule", "not_delivered <nil> <nil> true"},
		{"그 가지 안에서는 전달됨", eventJSON("rule_violation", "m4", "m4", "가하나", "the-rule"), "the-rule", "delivered <nil> <nil> <nil>"},
	} {
		h := rewound(t, "")
		h.first("s1", answer(c.event))
		h.confirm("가하나", c.item)
		_, out, errb := runCmd("judge-sessions")
		e := h.events()[0]
		expect(t, c.name+errb, fmt.Sprint(e["bucket"], " ", e["why"], " ", e["unseen_action"], " ", e["unseen_delivery"]), c.want)
		tot := h.total()
		by, _ := tot["disputed_by"].(map[string]any)
		n := map[bool]int{true: 1}
		basis, act, del := n[strings.Contains(c.want, "unseen_basis")], n[strings.HasSuffix(c.want, "true <nil>")], n[strings.HasSuffix(c.want, "<nil> true")]
		if basis == 1 {
			expect(t, c.name+" 불일치의 까닭", by["unseen_basis"], "1")
			expect(t, c.name+" 부른 수", h.calls(), "1") // 다시 물을 것이 없다
		}
		expect(t, c.name+" 집계", fmt.Sprint(tot["unseen_action"], tot["unseen_delivery"]), fmt.Sprint(act, del))
		has(t, c.name+" 보고서", out, fmt.Sprintf("보지 못한 말을 근거로 한 지목 %d(불일치), 다른 가지의 행동을 가리킨 교정 %d(행동 모름), 버려진 가지에서만 전달된 항목 %d(전달로 세지 않음)", basis, act, del))
	}
}

// 되감은 뒤에 다시 전달됐으면 전달된 것이다.
func TestRedeliveryAfterARewindCounts(t *testing.T) {
	h := rewound(t, "")
	h.rows(hookRow("2026-12-01T10:07:00.100Z", "s1", "", "the-rule"))
	h.first("s1", answer(eventJSON("rule_violation", "m8", "m8", "가하나", "the-rule")))
	h.confirm("가하나", "the-rule")
	runCmd("judge-sessions")
	expect(t, "갈래", h.events()[0]["bucket"], "delivered")
}

// 등록 시각을 몰라도 버려진 가지에서 전달됐으면 그때 있던 항목이다.
func TestDeliveryInAnAbandonedBranchProvesTheItemExisted(t *testing.T) {
	h := rewound(t, "")
	h.item("old-rule", "옛 규칙", false)
	h.rows(hookRow("2026-12-01T10:04:30.000Z", "s1", "", "old-rule"))
	h.first("s1", answer(eventJSON("rule_violation", "m8", "m8", "가하나", "old-rule")))
	h.confirm("가하나", "old-rule")
	runCmd("judge-sessions")
	expect(t, "갈래", h.events()[0]["bucket"], "not_delivered")
}

// hookNote 는 훅이 넣은 글이 붙은 줄이다.
func hookNote(uuid, ts string) string {
	b, _ := json.Marshal(map[string]any{"type": "attachment", "uuid": uuid, "timestamp": ts, "cwd": "/nowhere", "attachment": map[string]any{"type": "hook_additional_context"}})
	return string(b)
}

const rewindNote = "(여기서 대화를 m2 뒤로 되감았다. 아래의 에이전트는 토막(m3-m6)을 보지 못했다)\n[m7] 사용자"

// 가지의 경계는 입력에 사실로 적는다. 조각이 되감은 뒤에서 시작해도 안다.
func TestInputsMarkTheRewind(t *testing.T) {
	h := rewound(t, "")
	h.first("s1", answer(eventJSON("rule_violation", "m8", "m8", "가하나", "the-rule")))
	h.confirm("가하나", "the-rule")
	runCmd("judge-sessions")
	undelivered := "  전달: 2026-12-01 10:03:00 (m4 부터. m7 부터의 가지에는 전달되지 않음)\n"
	has(t, "1차", h.input(1), rewindNote, undelivered, "에이전트가 보지 못한 말이나 전달을 근거로 삼지 않는다", `"basis":`)
	has(t, "2차", h.input(2), rewindNote, "되감기: 잘못한 행동을 한 에이전트는 토막(m3-m6)을 보지 못했다\n", undelivered, "에이전트가 보지 못한 말이나 전달을 근거로 삼지 않는다")

	h = rewound(t, "  chunk_chars: 30\n")
	runCmd("judge-sessions")
	checked := 0
	for i := 1; i <= h.calls(); i++ {
		if _, rec, _ := strings.Cut(h.input(i), "\n[기록 "); strings.Contains(rec, "[m8]") && !strings.Contains(rec, "[m7]") {
			checked++
			has(t, "뒤 조각", h.input(i), "되감기: m7 부터의 에이전트는 토막(m3-m6)을 보지 못했다\n")
		}
	}
	expect(t, "본 조각", checked > 0, "true")
	_, out, _ := runCmd("judge-sessions", "--dry-run", "--json", "--rejudge")
	if !strings.Contains(out, `"rewound": 0`) {
		t.Error("판정할 것이 없는데 센다", out)
	}
	h = rewound(t, "")
	_, out, _ = runCmd("judge-sessions", "--dry-run")
	has(t, "dry-run", out, "대화를 되감은 세션 1개")
}

// 같은 글을 다시 보내면 되감은 뒤의 에이전트도 그 말을 보았다. 앞의 것과 합치지 않는다.
func TestResentPromptBelongsToBothBranches(t *testing.T) {
	h := newAuditHome(t, "")
	h.session("s1", under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("준비")), "u1"),
		under(line("u3", "2026-12-01T10:03:00.000Z", "user", "표로 써 줘"), "a2"), under(line("u4", "2026-12-01T10:03:10.000Z", "user", "표로 써 줘"), "a2"),
		under(line("a5", "2026-12-01T10:04:00.000Z", "assistant", text("목록")), "u4"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	runCmd("judge-sessions")
	has(t, "1차", h.input(1), "아래의 에이전트는 토막(m3)을 보지 못했다)\n[m4] 사용자 2026-12-01 10:03:10\n표로 써 줘\n")
}

// 갈라졌어도 되감기가 아닌 것이 있다: 한 메시지의 병렬 도구 호출, 끼어든 안내 줄, 압축, 부모가 없는 옛 기록.
func TestOtherForksAreNotRewinds(t *testing.T) {
	result := func(uuid, ts, call string) string {
		return line(uuid, ts, "user", []map[string]any{{"type": "tool_result", "tool_use_id": call, "content": "ok"}})
	}
	call := func(uuid, ts, id string) string {
		return inMessage(line(uuid, ts, "assistant", use(id, "Bash", map[string]any{"command": id})), "msg")
	}
	compact := strings.Replace(under(system("c", "2026-12-01T10:05:00.000Z", "compact_boundary"), ""), "{", `{"logicalParentUuid":"a9",`, 1)
	side := strings.Replace(under(line("x", "2026-12-01T10:02:00.000Z", "assistant", text("곁가지")), "u1"), "{", `{"isSidechain":true,`, 1)
	for name, ls := range map[string][]string{
		"병렬 호출": {under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""),
			under(call("a2", "2026-12-01T10:01:00.000Z", "t1"), "u1"), under(call("a3", "2026-12-01T10:01:01.000Z", "t2"), "a2"), under(call("a4", "2026-12-01T10:01:02.000Z", "t3"), "a3"),
			under(result("r4", "2026-12-01T10:01:03.000Z", "t3"), "a4"), under(result("r2", "2026-12-01T10:01:04.000Z", "t1"), "a2"), under(result("r3", "2026-12-01T10:01:05.000Z", "t2"), "a3"),
			under(line("a9", "2026-12-01T10:03:00.000Z", "assistant", text("끝")), "r2")}, // 다음 줄은 결과 하나에만 붙는다
		// 앞 호출의 결과에 도구가 넣은 글이 매달리고, 도는 동안 끼어든 글도 호출 옆에 매달린다.
		"호출 옆에 매달린 글": {under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""),
			under(call("a2", "2026-12-01T10:01:00.000Z", "t1"), "u1"), under(result("r2", "2026-12-01T10:01:01.000Z", "t1"), "a2"),
			strings.Replace(under(line("k", "2026-12-01T10:01:02.000Z", "user", "도구가 넣은 글"), "r2"), "{", `{"isMeta":true,`, 1),
			under(call("a3", "2026-12-01T10:01:03.000Z", "t2"), "a2"), under(line("p", "2026-12-01T10:01:30.000Z", "assistant", text("도는 중")), "a3"),
			under(result("r3", "2026-12-01T10:02:00.000Z", "t2"), "a3"), under(line("a9", "2026-12-01T10:03:00.000Z", "assistant", text("끝")), "r3")},
		"끼어든 글 뒤에 사용자가 말함": {under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""),
			under(call("a2", "2026-12-01T10:01:00.000Z", "t1"), "u1"), under(line("p", "2026-12-01T10:01:30.000Z", "assistant", text("도는 중")), "a2"),
			under(result("r2", "2026-12-01T10:02:00.000Z", "t1"), "a2"), under(line("u5", "2026-12-01T10:03:00.000Z", "user", "멈춰"), "r2")},
		"부모가 null 인 안내": {under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), "u1"),
			under(system("c", "2026-12-01T10:02:00.000Z", "compact_boundary"), ""), under(line("u4", "2026-12-01T10:03:00.000Z", "user", "이어서"), "c")},
		"부모가 null 인 붙임": {under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), "u1"),
			under(hookNote("h", "2026-12-01T10:02:00.000Z"), ""), under(line("u4", "2026-12-01T10:03:00.000Z", "user", "이어서"), "h")},
		"안내와 압축": {under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(system("i", "2026-12-01T10:00:30.000Z", "informational"), "u1"), side,
			under(line("a9", "2026-12-01T10:03:00.000Z", "assistant", text("하나")), "u1"), under(system("l", "2026-12-01T10:04:00.000Z", "local_command"), "a9"), compact,
			under(line("u6", "2026-12-01T10:06:00.000Z", "user", "이어서"), "c"), under(line("a7", "2026-12-01T10:07:00.000Z", "assistant", text("둘")), "u6")},
		"부모가 없음": {line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), "gone"),
			line("u3", "2026-12-01T10:02:00.000Z", "user", "둘"), under(line("a4", "2026-12-01T10:03:00.000Z", "assistant", text("셋")), "gone")},
	} {
		h := newAuditHome(t, "")
		h.session("s1", ls...)
		h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
		runCmd("judge-sessions")
		_, rec, ok := strings.Cut(h.input(1), "\n[세션 정보]")
		if !ok || strings.Contains(rec, "되감") {
			t.Errorf("%s:\n%s", name, rec)
		}
	}
}

// 같은 말에 답을 다시 만들면 앞의 답은 보지 못한 것이다.
func TestRegeneratedAnswerIsARewind(t *testing.T) {
	h := newAuditHome(t, "")
	h.session("s1", under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), "u1"),
		under(line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("둘")), "u1"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	runCmd("judge-sessions")
	has(t, "1차", h.input(1), "(여기서 대화를 m1 뒤로 되감았다. 아래의 에이전트는 토막(m2)을 보지 못했다)\n[m3] 에이전트")
}

// 첫 말로 되감으면 앞의 것이 모두 버려진 가지다.
func TestRewindToTheStart(t *testing.T) {
	h := newAuditHome(t, "")
	h.session("s1", under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), "u1"),
		under(line("u3", "2026-12-01T10:02:00.000Z", "user", "다시"), ""), under(line("a4", "2026-12-01T10:03:00.000Z", "assistant", text("둘")), "u3"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
	runCmd("judge-sessions")
	has(t, "1차", h.input(1), "(여기서 대화를 처음으로 되감았다. 아래의 에이전트는 토막(m1-m2)을 보지 못했다)\n[m3] 사용자")
}

// 1차가 근거의 자리를 틀리게 적었다고 사건을 버리지 않는다. 2차에는 에이전트가 본 말만 근거로 보인다.
func TestAWrongBasisDoesNotDropTheIncident(t *testing.T) {
	// 되감지 않은 세션에서 행동 뒤의 불평을 근거로 적었다.
	h := correctionHome(t, "")
	h.first("s1", answer(based(eventJSON("rule_violation", "m2", "m2", "가하나", ""), "m3")))
	h.confirm("가하나", "")
	runCmd("judge-sessions")
	expect(t, "행동 뒤의 말", fmt.Sprint(h.total()["incidents"], h.total()["disputed"]), "1 0")
	if strings.Contains(h.input(2), "근거가 된 말") {
		t.Error("행동 뒤의 말을 근거로 보인다")
	}
	// 거두고 다시 보낸 같은 말은 어느 쪽을 적어도 본 말이다.
	for _, basis := range []string{"m3", "m4"} {
		h := newAuditHome(t, "")
		h.session("s1", under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("준비")), "u1"),
			under(line("u3", "2026-12-01T10:03:00.000Z", "user", "표로 써 줘"), "a2"), under(line("u4", "2026-12-01T10:03:10.000Z", "user", "표로 써 줘"), "a2"),
			under(line("a5", "2026-12-01T10:04:00.000Z", "assistant", text("목록")), "u4"))
		h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""))
		h.first("s1", answer(based(eventJSON("rule_violation", "m5", "m5", "가하나", ""), basis)))
		h.confirm("가하나", "")
		runCmd("judge-sessions")
		expect(t, basis, fmt.Sprint(h.total()["incidents"], h.total()["disputed"]), "1 0")
		has(t, basis, h.input(2), "근거가 된 말: m4\n")
	}
	// 근거의 꼴이 달라도 판정은 실패하지 않는다.
	for _, b := range []string{`["m1"]`, `1`, `null`, `{}`} {
		h := correctionHome(t, "")
		h.first("s1", answer(strings.Replace(based(eventJSON("rule_violation", "m2", "m2", "가하나", ""), "X"), `"X"`, b, 1)))
		h.confirm("가하나", "")
		runCmd("judge-sessions")
		expect(t, "근거 "+b, h.total()["incidents"], "1")
	}
}

// 훅은 시작한 때를 원장에 적고, 기록의 줄은 그 앞뒤에 적힌다. 프롬프트의 전달은 그 프롬프트의 가지, 압축의 전달은 압축한 가지의 것이다.
func TestDeliveriesBelongToTheLineOfTheHook(t *testing.T) {
	for at, want := range map[string]string{"10:06:59.990": "delivered", "10:07:00.040": "delivered", "10:06:00.040": "not_delivered"} {
		h := rewound(t, "")
		h.item("new-rule", "규칙", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "new-rule"), hookRow("2026-12-01T"+at+"Z", "s1", "", "new-rule"))
		h.first("s1", answer(eventJSON("rule_violation", "m8", "m8", "가하나", "new-rule")))
		h.confirm("가하나", "new-rule")
		runCmd("judge-sessions")
		expect(t, at, h.events()[0]["bucket"], want)
	}
	// 되감고 압축했다. 압축 뒤에 다시 넣은 글은 경계 줄보다 먼저 적혔어도 압축한 가지의 것이다. 시작할 때 넣은 글은 어느 가지에서나 본 것이다.
	for _, ts := range []string{"2026-12-01T10:06:59.920Z", "2026-12-01T10:07:00.200Z", "2026-12-01T09:59:59.900Z", "2026-12-01T10:00:00.100Z"} {
		h := rewound(t, "")
		h.session("s1", under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), ""), under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("준비")), "u1"),
			under(line("u3", "2026-12-01T10:03:00.000Z", "user", "표로 써 줘"), "a2"), under(line("a4", "2026-12-01T10:04:00.000Z", "assistant", text("목록")), "u3"),
			strings.Replace(under(system("c", "2026-12-01T10:07:00.000Z", "compact_boundary"), ""), "{", `{"logicalParentUuid":"a2",`, 1),
			under(line("u7", "2026-12-01T10:08:00.000Z", "user", "요약해 줘"), "c"), under(line("a8", "2026-12-01T10:09:00.000Z", "assistant", text("요약")), "u7"))
		h.item("new-rule", "규칙", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "new-rule"), strings.Replace(hookRow(ts, "s1", "", "new-rule"), "UserPromptSubmit", "SessionStart", 1))
		h.first("s1", answer(eventJSON("rule_violation", "m6", "m6", "가하나", "new-rule")))
		h.confirm("가하나", "new-rule")
		runCmd("judge-sessions")
		has(t, "되감고 압축", h.input(1), "토막(m3-m4)을 보지 못했다)\n[m5]")
		expect(t, "압축 "+ts, h.events()[0]["bucket"], "delivered")
	}
}

// 곁의 줄은 가지를 만들지도, 전달의 자리를 옮기지도 않는다.
func TestSideLinesDoNotHideDeliveries(t *testing.T) {
	judged := func(act string, ts string, ls ...string) string {
		h := newAuditHome(t, "")
		h.session("s1", ls...)
		h.item("the-rule", "규칙", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "the-rule"), hookRow("2026-12-01T10:00:00.500Z", "s1", ""), strings.Replace(hookRow(ts, "s1", "", "the-rule"), "UserPromptSubmit", "PreToolUse", 1))
		h.first("s1", answer(eventJSON("rule_violation", act, act, "가하나", "the-rule")))
		h.confirm("가하나", "the-rule")
		runCmd("judge-sessions")
		return fmt.Sprint(h.events()[0]["bucket"])
	}
	first := under(line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), "")
	// 도구가 넣은 글이 결과에 매달리고, 사용자의 말도 그 결과에 이어진다.
	expect(t, "도구가 넣은 글", judged("m4", "2026-12-01T10:01:10.000Z", first,
		under(line("a2", "2026-12-01T10:01:00.000Z", "assistant", use("t1", "Bash", map[string]any{})), "u1"),
		under(line("r2", "2026-12-01T10:01:01.000Z", "user", []map[string]any{{"type": "tool_result", "tool_use_id": "t1", "content": "ok"}}), "a2"),
		strings.Replace(under(line("k", "2026-12-01T10:01:02.000Z", "user", "도구가 넣은 글"), "r2"), "{", `{"isMeta":true,`, 1),
		under(line("u3", "2026-12-01T10:02:00.000Z", "user", "계속"), "r2"), under(line("a4", "2026-12-01T10:03:00.000Z", "assistant", text("함")), "u3")), "delivered")
	// 버려진 가지의 붙임에 늦은 시각이 적혀 있다. 되감은 뒤의 호출에 붙은 전달을 버려진 가지로 끌어가면 안 된다.
	expect(t, "붙임의 시각", judged("m5", "2026-12-01T10:05:00.500Z", first,
		under(line("u2", "2026-12-01T10:01:00.000Z", "user", "하나"), "u1"), under(hookNote("h", "2026-12-01T10:30:00.000Z"), "u2"),
		under(line("u3", "2026-12-01T10:04:00.000Z", "user", "둘"), "u1"), under(line("a4", "2026-12-01T10:05:00.000Z", "assistant", use("t1", "Bash", map[string]any{})), "u3"),
		under(line("a5", "2026-12-01T10:06:00.000Z", "assistant", text("함")), "a4")), "delivered")
}

// 버린 가지로 돌아오면 돌아온 자리에서 보지 못한 토막을 다시 적는다.
func TestReturningToTheFirstBranchIsMarked(t *testing.T) {
	h := rewound(t, "")
	p := h.fake + "/projects/s1.jsonl"
	h.write(p, h.read(p)+under(line("u9", "2026-12-01T10:09:00.000Z", "user", "앞의 것으로 하자"), "a6")+"\n"+under(line("a10", "2026-12-01T10:10:00.000Z", "assistant", text("표로 갑니다")), "u9")+"\n")
	runCmd("judge-sessions")
	has(t, "1차", h.input(1), rewindNote, "(여기서 대화를 m6 뒤로 되감았다. 아래의 에이전트는 토막(m7-m8)을 보지 못했다)\n[m9] 사용자")
}

func (h auditHome) read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(b)
}

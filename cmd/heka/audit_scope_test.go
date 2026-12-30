package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const topOnly = "  model_scope:\n    - item: top-rule\n      models: [\"claude-top-*\"]\n"

// scoped 는 같은 필수 항목을 전달받고 어긴 두 세션이다. s1 의 본체는 claude-top-1, s2 의 본체는 claude-mid-1 이다.
func scoped(t *testing.T, extra string) auditHome {
	h := newAuditHome(t, extra)
	h.item("top-rule", "윗모델은 직접 하지 않는다", true)
	h.item("any-rule", "누구나 지킨다", false)
	for id, model := range map[string]string{"s1": "claude-top-1", "s2": "claude-mid-1"} {
		h.session(id, line(id+"-1", "2026-12-01T10:00:00.000Z", "user", "세션이름 "+id+" 시작"),
			byModel(line(id+"-2", "2026-12-01T10:01:00.000Z", "assistant", text("직접 했습니다")), model),
			line(id+"-3", "2026-12-01T10:02:00.000Z", "user", "다음 일"),
			byModel(line(id+"-4", "2026-12-01T10:03:00.000Z", "assistant", text("또 했습니다")), model))
		h.rows(hookRow("2026-12-01T10:00:00.500Z", id, "", "top-rule", "any-rule"))
		h.first(id, strings.Replace(answer(eventJSON("rule_violation", "m2", "m2", "가하나", "top-rule")), `"items":[]`, `"items":[{"id":"top-rule","verdict":"violated"}]`, 1))
	}
	h.confirm("가하나", "top-rule")
	return h
}

func (h auditHome) judge() {
	h.t.Helper()
	if code, out, errb := runCmd("judge-sessions"); code != 0 {
		h.t.Fatal(code, out, errb)
	}
}

func (h auditHome) report() string {
	h.t.Helper()
	code, out, errb := runCmd("incidents")
	if code != 0 {
		h.t.Fatal(errb)
	}
	return out
}

func verdict(total map[string]any, k string) any { return total["items"].(map[string]any)[k] }

// 같은 항목의 같은 위반이라도 정해 둔 모델의 것만 센다. 나머지는 없애지 않고 따로 보인다.
func TestModelScopeCountsOnlyTheNamedModels(t *testing.T) {
	h := scoped(t, topOnly)
	h.judge()
	got := h.total()
	for k, want := range map[string]string{"incidents": "1", "delivered": "1", "rule_violations": "1", "out_of_scope": "1", "out_of_scope_items": "1", "scope_model_unknown": "0", "judged": "2"} {
		expect(t, k, got[k], want)
	}
	expect(t, "어김", verdict(got, "violated"), "1")
	has(t, "보고서", h.report(), "- 적용 대상이 아닌 모델: 사건 1, 불일치 0, 필수 항목 판정 1", "top-rule(사건 1, 불일치 0, 판정 1)", "| top-rule | 1 |")
}

// 어느 모델에 거는지는 판정이 아니라 집계의 설정이다. 바꾸면 다시 묻지 않고 지난 줄에 적용된다.
func TestModelScopeAppliesWithoutRejudging(t *testing.T) {
	h := scoped(t, "")
	h.judge()
	calls := h.calls()
	expect(t, "설정 없음", h.total()["incidents"], "2")
	if out := h.report(); strings.Contains(out, "적용 대상이 아닌 모델") {
		t.Errorf("설정이 없는데 줄이 있다:\n%s", out)
	}
	h.config("1", topOnly)
	expect(t, "윗모델만", h.total()["incidents"], "1")
	h.config("1", strings.Replace(topOnly, "claude-top-*", "claude-none-*", 1))
	expect(t, "둘 다 아님", h.total()["incidents"], "0")
	expect(t, "둘 다 아님의 어김", verdict(h.total(), "violated"), "0")
	h.config("1", strings.Replace(topOnly, "top-rule", "any-rule", 1))
	expect(t, "다른 항목", h.total()["incidents"], "2")
	if h.calls() != calls {
		t.Errorf("다시 물었다: %d -> %d", calls, h.calls())
	}
}

// 모델 칸이 없던 때의 줄은 세션 기록에서 찾고, 기록도 없어졌으면 세되 모델 모름으로 알린다.
func TestModelScopeOnRowsWithoutTheModel(t *testing.T) {
	h := scoped(t, topOnly)
	h.judge()
	for _, f := range ledgerFiles(t, h.home) {
		b := h.read(f)
		if !strings.Contains(b, `"model":"claude-mid-1"`) && strings.Contains(b, "session_judge") {
			t.Errorf("원장에 모델이 없다: %s", f)
		}
		b = regexp.MustCompile(`,"models?":("[^"]*"|\[[^\]]*\])`).ReplaceAllString(b, "")
		if strings.Contains(b, "claude-") {
			t.Fatalf("모델을 다 지우지 못했다")
		}
		h.write(f, b)
	}
	expect(t, "기록에서 찾음", h.total()["incidents"], "1")
	expect(t, "기록에서 찾음: 모름", h.total()["scope_model_unknown"], "0")
	for _, s := range []string{"s1", "s2"} {
		if err := os.Remove(filepath.Join(h.fake, "projects", s+".jsonl")); err != nil {
			t.Fatal(err)
		}
	}
	expect(t, "기록 없음", h.total()["incidents"], "2")
	expect(t, "기록 없음: 모름", h.total()["scope_model_unknown"], "2")
	expect(t, "기록 없음: 어김", verdict(h.total(), "violated"), "2")
	has(t, "보고서", h.report(), "> 경고: 본체의 모델이나 고른 항목을 알 수 없어")
}

// 고른 항목을 적지 않던 때의 불일치는 어느 항목의 것인지 모르므로, 불일치로 둔 채 알린다.
func TestModelScopeOnOldDisputes(t *testing.T) {
	h := scoped(t, topOnly)
	h.confirm("가하나", "")
	h.judge()
	for _, f := range ledgerFiles(t, h.home) {
		h.write(f, regexp.MustCompile(`,"(models?|picks)":("[^"]*"|\[[^\]]*\])`).ReplaceAllString(h.read(f), ""))
	}
	got := h.total()
	expect(t, "불일치", got["disputed"], "2")
	expect(t, "모름", got["scope_model_unknown"], "2")
	expect(t, "뺀 불일치", got["out_of_scope_disputed"], "0")
	h.config("1", "")
	expect(t, "설정 없음", h.total()["scope_model_unknown"], "0")
}

func ledgerFiles(t *testing.T, home string) []string {
	t.Helper()
	fs, err := filepath.Glob(filepath.Join(home, "ledger", "*.jsonl"))
	if err != nil || len(fs) == 0 {
		t.Fatal(err, "원장이 없다")
	}
	return fs
}

// 불일치는 두 답이 고른 항목이 모두 대상 밖일 때만 뺀다. 한쪽이 걸리는 항목을 골랐으면 여전히 갈린 것이다.
func TestModelScopeOnDisputes(t *testing.T) {
	for _, c := range []struct{ name, confirm, disputed, out string }{
		{"2차가 고르지 않음", `{"real":true,"item":""}`, "1", "1"},
		{"2차가 사건이 아니라고 봄", `{"real":false,"item":""}`, "1", "1"},
		{"2차가 걸리는 항목을 고름", `{"real":true,"item":"any-rule"}`, "2", "0"},
	} {
		h := scoped(t, topOnly)
		h.write(filepath.Join(h.fake, "confirm", "가하나"), c.confirm)
		h.judge()
		got := h.total()
		expect(t, c.name+": 불일치", got["disputed"], c.disputed)
		expect(t, c.name+": 뺀 불일치", got["out_of_scope_disputed"], c.out)
		expect(t, c.name+": 사건", got["incidents"], "0")
		// 1차만 어김이라 한 판정은 갈림이다. s2 의 본체에는 이 항목이 걸리지 않으므로 갈림에서도 빠진다.
		expect(t, c.name+": 갈림", verdict(got, "split"), "1")
	}
}

// 한 세션에서 모델이 바뀌면 행동마다 그때의 모델로 가른다. 걸리는 모델이 어긴 것이 하나라도 있으면 어김이다.
func TestModelScopeFollowsTheActionInOneSession(t *testing.T) {
	for _, c := range []struct{ name, first, second, incidents, violated, items string }{
		{"둘 다 어김", "claude-mid-1", "claude-top-1", "1", "1", "0"},
		{"대상 밖의 모델만 어김", "claude-mid-1", "", "0", "0", "1"},
	} {
		h := scoped(t, topOnly)
		_ = os.Remove(filepath.Join(h.home, "ledger", "2026-12.jsonl"))
		h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1 시작"),
			byModel(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("직접 했습니다")), c.first),
			byModel(line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("모델을 바꿨습니다")), "claude-top-1"))
		h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", "", "top-rule"))
		evs := []string{eventJSON("rule_violation", "m2", "m2", "가하나", "top-rule")}
		if c.second != "" {
			evs = append(evs, eventJSON("rule_violation", "m3", "m3", "가하나", "top-rule"))
		}
		h.first("s1", strings.Replace(answer(evs...), `"items":[]`, `"items":[{"id":"top-rule","verdict":"violated"}]`, 1))
		h.judge()
		got := h.total()
		expect(t, c.name+": 사건", got["incidents"], c.incidents)
		expect(t, c.name+": 뺀 사건", got["out_of_scope"], "1")
		expect(t, c.name+": 어김", verdict(got, "violated"), c.violated)
		expect(t, c.name+": 뺀 판정", got["out_of_scope_items"], c.items)
	}
}

// 없는 항목의 id 를 적으면 조용히 아무것도 빼지 않으므로 알린다.
func TestModelScopeWarnsAboutUnknownItems(t *testing.T) {
	h := scoped(t, strings.Replace(topOnly, "top-rule", "top-rul", 1))
	h.judge()
	has(t, "보고서", h.report(), "> 경고: session_judge.model_scope 에 적힌 항목이 없습니다: top-rul")
}

// verdictIs 는 1차의 답에 top-rule 의 판정을 넣는다.
func verdictIs(v string, evs ...string) string {
	return strings.Replace(answer(evs...), `"items":[]`, `"items":[{"id":"top-rule","verdict":"`+v+`"}]`, 1)
}

// 어느 모델에도 맞지 않는 글롭은 항목의 것을 모두 뺀다. 정상 설정과 구별되게 본 모델과 함께 알린다.
func TestModelScopeWarnsWhenAGlobMatchesNothing(t *testing.T) {
	h := scoped(t, "")
	h.judge()
	unmatched, all := "본체 모델 가운데 하나에도 맞지 않습니다", "모두 대상 밖으로 빠졌습니다"
	for _, g := range []string{"claude-topp-*", "top", "Claude-Top-*"} {
		h.config("1", strings.Replace(topOnly, "claude-top-*", g, 1))
		has(t, g, h.report(), "> 경고: session_judge.model_scope 의 top-rule 에 적힌 "+`"`+g+`"`, unmatched, "본 모델: claude-mid-1, claude-top-1", "> 경고: top-rule 의 것이 "+all+"(사건 2, 불일치 0, 판정 2)")
	}
	// 맞는 글롭과 나란히 적힌 것도 하나씩 본다. 이때 세는 것은 남아 있다.
	h.config("1", strings.Replace(topOnly, `["claude-top-*"]`, `["claude-top-*", "claude-topp-*"]`, 1))
	if out := h.report(); !strings.Contains(out, `"claude-topp-*"`) || strings.Contains(out, `"claude-top-*"`) || strings.Contains(out, all) {
		t.Errorf("글롭마다 보지 않는다:\n%s", out)
	}
	h.config("1", topOnly)
	if out := h.report(); strings.Contains(out, unmatched) || strings.Contains(out, all) {
		t.Errorf("맞는 설정에 경고가 있다:\n%s", out)
	}
	// 앞뒤의 공백은 다듬는다.
	h.config("1", strings.NewReplacer("claude-top-*", " claude-top-* ", "item: top-rule", `item: " top-rule"`).Replace(topOnly))
	expect(t, "공백", h.total()["incidents"], "1")
	if out := h.report(); strings.Contains(out, "model_scope 의") {
		t.Errorf("다듬은 글롭에 경고가 있다:\n%s", out)
	}
}

// 행동의 모델을 모르면 사건을 세므로, 그 항목의 판정도 센다.
func TestModelScopeUnknownActionKeepsTheVerdict(t *testing.T) {
	h := scoped(t, topOnly)
	h.session("s2", line("s2-1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s2 시작"),
		line("s2-2", "2026-12-01T10:01:00.000Z", "assistant", text("직접 했습니다")),
		byModel(line("s2-3", "2026-12-01T10:03:00.000Z", "assistant", text("또 했습니다")), "claude-mid-1"))
	h.judge()
	got := h.total()
	expect(t, "사건", got["incidents"], "2")
	expect(t, "모름", got["scope_model_unknown"], "1")
	expect(t, "어김", verdict(got, "violated"), "2")
	expect(t, "뺀 판정", got["out_of_scope_items"], "0")
}

// 대상 밖의 것도 날짜가 범위 밖이면 범위 밖으로 세고, 그 가운데 몇인지 적는다.
func TestModelScopeOutsideTheRange(t *testing.T) {
	h := scoped(t, "")
	h.session("s2", line("s2-1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s2 시작"),
		byModel(line("s2-2", "2026-12-01T10:01:00.000Z", "assistant", text("직접 했습니다")), "claude-mid-1"),
		byModel(line("s2-3", "2026-12-02T10:00:00.000Z", "assistant", text("또 했습니다")), "claude-mid-1"))
	h.judge()
	outside := func(args ...string) map[string]any { return h.raw(args...)["outside_range"].(map[string]any) }
	before := outside("--since", "2026-12-02")
	expect(t, "설정 없음", fmt.Sprint(before["incidents"], before["sessions"]), "1 1")
	h.config("1", topOnly)
	got := outside("--since", "2026-12-02")
	expect(t, "설정 있음", fmt.Sprint(got["incidents"], got["sessions"], got["out_of_scope_incidents"]), "1 1 1")
	_, out, _ := runCmd("incidents", "--since", "2026-12-02")
	has(t, "보고서", out, "- 범위 밖: 사건 1, 불일치 0, 필수 항목 판정 0(그중 대상 밖 모델의 것 사건 1, 불일치 0, 판정 0)")
	if strings.Contains(out, "사건 1건이 기간 밖에 있습니다") {
		t.Error("대상 밖의 사건을 기간 밖에 있다고 경고한다")
	}
	got = outside("--until", "2026-12-01")
	expect(t, "판정", fmt.Sprint(got["items"], got["out_of_scope_items"]), "1 1")
}

// 기간을 나눈 표에 뺀 몫이 보여야 모델이 바뀐 것을 나아진 것으로 읽지 않는다. 설정이 없으면 표는 그대로다.
func TestModelScopeColumnInTables(t *testing.T) {
	h := scoped(t, "")
	h.judge()
	_, out, _ := runCmd("incidents", "--split", "2026-12-01", "--by", "day")
	if strings.Contains(out, "대상 밖") {
		t.Errorf("설정이 없는데 열이 있다:\n%s", out)
	}
	h.config("1", topOnly)
	_, out, _ = runCmd("incidents", "--split", "2026-12-01", "--by", "day")
	if n := strings.Count(out, "| 갈림 | 대상 밖(사건/불일치/판정) |\n"); n != 3 {
		t.Errorf("열이 있는 표 %d개, 기대 3개:\n%s", n, out)
	}
	for _, label := range []string{"전체", "2026-12-01 부터", "2026-12-01"} {
		if !regexp.MustCompile(`(?m)^\| ` + label + ` \|.*\| 1/0/1 \|$`).MatchString(out) {
			t.Errorf("%s 의 줄에 뺀 수가 없다:\n%s", label, out)
		}
	}
}

// 1차가 걸리는 항목을, 2차가 대상 밖의 항목을 골라도 갈린 것이다.
func TestModelScopeKeepsDisputesWithAnApplicableFirstChoice(t *testing.T) {
	h := scoped(t, topOnly)
	h.first("s2", answer(eventJSON("rule_violation", "m2", "m2", "가하나", "any-rule")))
	h.judge()
	got := h.total()
	expect(t, "불일치", fmt.Sprint(got["disputed"], got["out_of_scope_disputed"]), "1 0")
}

// 세션의 모델이 모두 대상 밖이면 지킨 것도 그 항목의 성적이 아니다.
func TestModelScopeLeavesOutKeptVerdicts(t *testing.T) {
	h := scoped(t, topOnly)
	h.first("s1", verdictIs("kept"))
	h.first("s2", verdictIs("kept"))
	h.judge()
	got := h.total()
	expect(t, "지킴", fmt.Sprint(verdict(got, "kept"), got["out_of_scope_items"]), "1 1")
}

// 모델이 섞인 세션의 갈림은 사건이 없으면 그 항목을 고른 불일치로 가린다. 사건이 여럿이면 하나라도 걸리면 남긴다.
func TestModelScopeVerdictsInMixedSessions(t *testing.T) {
	two := []string{eventJSON("rule_violation", "m2", "m2", "가하나", "top-rule"), eventJSON("rule_violation", "m3", "m3", "가하나", "top-rule")}
	for _, c := range []struct {
		name, m2, m3, confirm string
		events                []string
		verdict, count, out   string
	}{
		{"대상 밖의 불일치", "claude-mid-1", "claude-top-1", "", two[:1], "split", "0", "1"},
		{"걸리는 불일치", "claude-top-1", "claude-mid-1", "", two[:1], "split", "1", "0"},
		{"걸리는 사건이 먼저", "claude-top-1", "claude-mid-1", "top-rule", two, "violated", "1", "0"},
		{"걸리는 사건이 나중", "claude-mid-1", "claude-top-1", "top-rule", two, "violated", "1", "0"},
	} {
		h := scoped(t, topOnly)
		_ = os.Remove(filepath.Join(h.home, "ledger", "2026-12.jsonl"))
		h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1 시작"),
			byModel(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("하나")), c.m2),
			byModel(line("a3", "2026-12-01T10:02:00.000Z", "assistant", text("둘")), c.m3))
		h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", "", "top-rule"))
		h.first("s1", verdictIs("violated", c.events...))
		h.confirm("가하나", c.confirm)
		h.judge()
		got := h.total()
		expect(t, c.name, fmt.Sprint(verdict(got, c.verdict), got["out_of_scope_items"]), c.count+" "+c.out)
	}
}

// 한 항목의 사건이 여럿 빠지면 모두 더해 보인다.
func TestModelScopeSumsEventsOfAnItem(t *testing.T) {
	h := scoped(t, topOnly)
	h.first("s2", verdictIs("violated", eventJSON("rule_violation", "m2", "m2", "가하나", "top-rule"), eventJSON("rule_violation", "m4", "m4", "가하나", "top-rule")))
	h.judge()
	has(t, "보고서", h.report(), "top-rule(사건 2, 불일치 0, 판정 1)")
}

// 보지 못한 말을 근거로 한 지목도 고른 항목과 모델을 적어야 가를 수 있다.
func TestModelScopeOnUnseenBasis(t *testing.T) {
	h := rewound(t, strings.Replace(topOnly, "top-rule", "the-rule", 1))
	p := filepath.Join(h.fake, "projects", "s1.jsonl")
	lines := strings.Split(strings.TrimSpace(h.read(p)), "\n")
	for i, l := range lines {
		if strings.Contains(l, `"type":"assistant"`) {
			lines[i] = byModel(l, "claude-mid-1")
		}
	}
	h.write(p, strings.Join(lines, "\n")+"\n")
	h.first("s1", answer(eventJSON("user_correction", "m5", "m8", "가하나", "the-rule")))
	h.judge()
	e := h.events()[0]
	expect(t, "까닭", fmt.Sprintf("%v %v %v", e["why"], e["picks"], e["model"]), "unseen_basis [the-rule] claude-mid-1")
	expect(t, "뺀 불일치", h.total()["out_of_scope_disputed"], "1")
}

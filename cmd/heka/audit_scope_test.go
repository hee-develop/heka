package main

import (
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

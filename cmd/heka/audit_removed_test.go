package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hee-develop/heka/internal/ledger"
)

// commit 은 데이터 폴더의 items 를 그 시각의 커밋으로 남긴다.
func (h auditHome) commit(ts string) {
	h.t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A", "items"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		c := exec.Command("git", append([]string{"-C", h.home, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		c.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+ts)
		if out, err := c.CombinedOutput(); err != nil {
			h.t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
}

// remove 는 항목을 지우고 검토의 결정(merge|drop-old|drop-new)을 원장에 남긴다. into 는 남은 항목이다.
func (h auditHome) remove(ts, id, decision, into string) {
	h.t.Helper()
	if err := os.Remove(filepath.Join(h.home, "items", id+".md")); err != nil {
		h.t.Fatal(err)
	}
	pair := []ledger.Injected{{ID: id}, {ID: into}}
	if decision == "drop-old" {
		pair = []ledger.Injected{{ID: into}, {ID: id}}
	}
	for _, r := range []ledger.Row{
		{TS: ts, Event: "retire", Moment: "retire", Reason: "사유", Injected: []ledger.Injected{{ID: id}}},
		{TS: ts, Event: "review", Moment: decision, Reason: decision, Injected: pair},
	} {
		b, _ := json.Marshal(r)
		h.rows(string(b))
	}
	h.commit(ts)
}

// removedHome 은 12월 1일의 행동 m2 전에 있던 old-rule 이 12월 5일에 지워진 데이터 폴더다. 남은 new-rule 은 그날 등록됐다.
func removedHome(t *testing.T, decision, extra string) auditHome {
	h := correctionHome(t, extra)
	h.item("old-rule", "그때의 글", true)
	h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"))
	h.commit("2026-11-25T00:00:01Z")
	h.item("old-rule", "나중에 고친 글", true)
	h.commit("2026-12-03T00:00:00Z")
	h.item("new-rule", "남은 글", true)
	h.rows(addRow("2026-12-05T00:00:00.000Z", "new-rule"))
	h.remove("2026-12-05T00:00:01.000Z", "old-rule", decision, "new-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 old-rule new-rule", "")))
	h.confirm("가하나", "old-rule")
	return h
}

func (h auditHome) one() map[string]any {
	h.t.Helper()
	h.judge()
	es := h.events()
	if len(es) != 1 {
		h.t.Fatalf("사건 = %v", es)
	}
	return es[0]
}

// 행동 때 있던 항목은 나중에 지워졌어도 다루는 항목이다. 빼면 "미등록"이 부푼다.
func TestRemovedItemThatExistedIsMatched(t *testing.T) {
	for decision, note := range map[string]string{"merge": "new-rule 에 합쳐짐", "drop-old": "new-rule 로 대체됨", "drop-new": "new-rule 로 대체됨"} {
		h := removedHome(t, decision, "")
		e := h.one()
		expect(t, decision, fmt.Sprint(e["bucket"], " ", e["item"], " ", e["item_removed"]), "not_delivered old-rule true")
		has(t, decision+" 2차", h.input(2), "- id: old-rule\n  등록: 2026-11-25 00:00:00\n  지워짐: 2026-12-05 00:00:01 ("+note+")\n  전달: 이 세션에 없음\n  주입문: 그때의 글\n")
		then, later, _ := strings.Cut(h.input(2), "[나중에 등록된 항목]\n-")
		if strings.Contains(then, "id: new-rule") || !strings.Contains(later, "id: new-rule") {
			t.Errorf("%s: 나중 항목의 자리가 다르다", decision)
		}
		expect(t, "집계", h.total()["removed_item"], "1")
		has(t, "보고서", h.report(), "- 지금은 지워진 항목이 다루는 사건: 1")
	}
}

// 지워진 항목도 그 세션에 전달됐으면 1차에 보이고, 전달 줄은 옛 id 의 것으로 따진다.
func TestRemovedItemDelivered(t *testing.T) {
	h := removedHome(t, "merge", "")
	h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", "old-rule"))
	h.first("s1", strings.Replace(answer(eventJSON("rule_violation", "m2", "m2", "가하나", "old-rule")), `"items":[]`, `"items":[{"id":"old-rule","verdict":"violated"}]`, 1))
	e := h.one()
	expect(t, "갈래", fmt.Sprint(e["bucket"], " ", e["item"], " ", e["item_removed"]), "delivered old-rule true")
	has(t, "1차", h.input(1), "- id: old-rule\n  필수: 예\n", "지워짐: 2026-12-05 00:00:01 (new-rule 에 합쳐짐)", "주입문: 그때의 글\n")
	expect(t, "어김", verdict(h.total(), "violated"), "1")
}

// 행동 때 없던 항목은 후보가 아니다: 행동 뒤에 등록됐다 지워진 것과 행동 전에 지워진 것.
func TestRemovedItemThatDidNotExistIsNotACandidate(t *testing.T) {
	h := removedHome(t, "merge", "")
	h.item("brief-rule", "잠깐 있던 글", false)
	h.rows(addRow("2026-12-02T00:00:00.000Z", "brief-rule"))
	h.commit("2026-12-02T00:00:01Z")
	h.remove("2026-12-04T00:00:00.000Z", "brief-rule", "merge", "new-rule")
	h.item("gone-rule", "먼저 지워진 글", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "gone-rule"))
	h.commit("2026-11-20T00:00:01Z")
	h.remove("2026-11-30T00:00:00.000Z", "gone-rule", "merge", "new-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 old-rule brief-rule gone-rule", "")))
	h.one()
	has(t, "2차", h.input(2), "id: old-rule")
	for _, id := range []string{"brief-rule", "gone-rule"} {
		if strings.Contains(h.input(2), "id: "+id) {
			t.Errorf("그때 없던 %s 가 후보에 있다", id)
		}
	}
}

// 두 답이 옛 항목과 그것이 합쳐진 항목을 하나씩 골랐으면 같은 항목이다. 대체된 것은 내용이 다르므로 갈린 것이다.
func TestMergedItemsAreTheSameChoice(t *testing.T) {
	for _, c := range []struct{ decision, second, want string }{
		{"merge", "live-rule", "delivered old-rule"},
		{"drop-old", "live-rule", "disputed <nil>"},
	} {
		h := removedHome(t, c.decision, "")
		h.item("live-rule", "전부터 있던 글", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:30.000Z", "s1", "", "old-rule"))
		h.item("old-rule", "다시 만든 글", true)
		h.remove("2026-12-06T00:00:00.000Z", "old-rule", c.decision, "live-rule")
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 live-rule", "old-rule")))
		h.confirm("가하나", c.second)
		e := h.one()
		expect(t, c.decision, fmt.Sprint(e["bucket"], " ", e["item"]), c.want)
	}
	// 2차가 그때 없던 합친 항목을 나중 항목으로 골랐어도, 1차가 고른 옛 항목이 그때 있었다.
	h := removedHome(t, "merge", "")
	h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", "old-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 new-rule", "old-rule")))
	h.write(filepath.Join(h.fake, "confirm", "가하나"), `{"real":true,"item":"","later_item":"new-rule"}`)
	e := h.one()
	expect(t, "나중 항목", fmt.Sprint(e["bucket"], " ", e["item"]), "delivered old-rule")
}

// 행동 전에 지워진 항목은 어길 수 없으므로, 전달받은 것이어도 1차의 선택은 무효다.
func TestItemRemovedBeforeTheActionIsVoid(t *testing.T) {
	h := correctionHome(t, "")
	h.item("old-rule", "그때의 글", false)
	h.item("live-rule", "다른 글", false)
	h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule"))
	h.commit("2026-11-25T00:00:01Z")
	h.remove("2026-12-01T10:00:30.000Z", "old-rule", "drop-old", "live-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", "old-rule")))
	h.confirm("가하나", "")
	e := h.one()
	expect(t, "갈래", fmt.Sprint(e["bucket"], " ", e["first_void"]), "unregistered removed_earlier")
	has(t, "보고서", h.report(), "그 행동 전에 지워진 항목을 고름 1")
}

// 지워진 후보는 전달된 것 말고는 낱말이 겹치는 위의 몇 개만 넣어 입력이 한없이 늘지 않게 한다.
func TestRemovedCandidatesAreCapped(t *testing.T) {
	h := removedHome(t, "merge", "")
	words := "가하나 old-rule"
	for i := range 8 {
		id := fmt.Sprintf("extra%d-rule", i)
		words += " " + id
		h.item(id, "글", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", id))
	}
	h.commit("2026-11-25T00:00:02Z")
	for i := range 8 {
		h.remove("2026-12-05T00:00:02.000Z", fmt.Sprintf("extra%d-rule", i), "merge", "new-rule")
	}
	h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", "extra7-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", words, "")))
	h.confirm("가하나", "")
	h.one()
	if n := strings.Count(h.input(2), "  지워짐: "); n < 5 || n > 6 || !strings.Contains(h.input(2), "id: extra7-rule") {
		t.Errorf("지워진 후보 %d개:\n%s", n, h.input(2))
	}
}

// 이력을 읽을 수 없으면 지금 있는 항목만으로 판정하고 알린다.
func TestRemovedItemsNeedTheHistory(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "글", false)
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", "")))
	h.confirm("가하나", "")
	for _, args := range [][]string{{"judge-sessions", "--dry-run"}, {"judge-sessions"}} {
		code, _, errb := runCmd(args...)
		if code != 0 || !strings.Contains(errb, "지워진 항목은 후보에서 빠집니다") {
			t.Errorf("%v = %d %q", args, code, errb)
		}
	}
	expect(t, "사건", h.total()["incidents"], "1")
	h2 := removedHome(t, "merge", "")
	if _, _, errb := runCmd("judge-sessions"); strings.Contains(errb, "지워진 항목은") {
		t.Errorf("이력이 있는데 알린다: %s", errb)
	}
	expect(t, "이력 있음", h2.total()["incidents"], "1")
}

// model_scope 는 합침을 따라간다. 남은 항목에 적은 것이 거기 합쳐진 옛 id 에도 걸리고, 대체된 것에는 걸리지 않는다.
func TestModelScopeFollowsMerges(t *testing.T) {
	scope := "  model_scope:\n    - item: new-rule\n      models: [\"claude-top-*\"]\n"
	for decision, want := range map[string]string{"merge": "0 1", "drop-old": "1 0"} {
		h := removedHome(t, decision, scope)
		h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), byModel(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("했음")), "claude-mid-1"),
			line("u3", "2026-12-01T10:03:00.000Z", "user", "틀렸다"))
		h.one()
		expect(t, decision, fmt.Sprint(h.total()["incidents"], h.total()["out_of_scope"]), want)
	}
}

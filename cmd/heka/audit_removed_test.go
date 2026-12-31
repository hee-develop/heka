package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
		if r.Moment == "" {
			continue // 검토를 거치지 않고 지웠다
		}
		b, _ := json.Marshal(r)
		h.rows(string(b))
	}
	h.commit(ts)
}

// removeAll 은 항목들을 한 커밋으로 지우고 into 에 합쳤다고 남긴다.
func (h auditHome) removeAll(ts, into string, ids ...string) {
	h.t.Helper()
	for _, id := range ids {
		if err := os.Remove(filepath.Join(h.home, "items", id+".md")); err != nil {
			h.t.Fatal(err)
		}
		h.rows(ledgerRow(ts, "retire", "retire", id), ledgerRow(ts, "review", "merge", id, into))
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
	for decision, note := range map[string]string{"merge": " (new-rule 에 합쳐짐)", "drop-old": " (new-rule 로 대체됨)", "drop-new": " (new-rule 로 대체됨)", "": ""} {
		h := removedHome(t, decision, "")
		e := h.one()
		expect(t, decision, fmt.Sprint(e["bucket"], " ", e["item"]), "not_delivered old-rule")
		has(t, decision+" 2차", h.input(2), "- id: old-rule\n  등록: 2026-11-25 00:00:00\n  지워짐: 2026-12-05 00:00:01"+note+"\n  전달: 이 세션에 없음\n  주입문: 그때의 글\n")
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
	expect(t, "갈래", fmt.Sprint(e["bucket"], " ", e["item"], " ", e["item_removed"]), "delivered old-rule merged")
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

// 지워진 후보는 전달된 것과 주제어가 맞은 것 말고는 낱말이 겹치는 위의 몇 개만 넣어 입력이 한없이 늘지 않게 한다.
func TestRemovedCandidatesAreCapped(t *testing.T) {
	h := removedHome(t, "merge", "")
	words := "가하나 겹치는 낱말"
	add := func(id string) {
		h.item(id, "겹치는 낱말", false)
		h.rows(addRow("2026-11-25T00:00:00.000Z", id))
	}
	var ids []string
	for i := range 8 {
		ids = append(ids, fmt.Sprintf("topic%d-rule", i))
		words += " " + ids[i] // id 가 곧 주제어다
	}
	for i := range 23 {
		ids = append(ids, fmt.Sprintf("word%02d-rule", i))
	}
	for _, id := range ids {
		add(id)
	}
	h.commit("2026-11-25T00:00:02Z")
	h.removeAll("2026-12-05T00:00:02.000Z", "new-rule", ids...)
	h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", "word22-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", words, "")))
	h.confirm("가하나", "")
	h.one()
	in := h.input(2)
	expect(t, "주제어가 맞은 것", strings.Count(in, "- id: topic"), "8")
	if n := strings.Count(in, "  지워짐: ") - 8; n != 21 || !strings.Contains(in, "id: word22-rule") {
		t.Errorf("낱말과 전달로 든 지워진 후보 %d개, 기대 21개:\n%s", n, in)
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

// 버린 항목은 내용이 틀려서 버린 것일 수 있다. 합쳐진 것과 섞어 세지 않는다.
func TestRemovedItemsAreSplitByRelation(t *testing.T) {
	for decision, c := range map[string][2]string{"merge": {"merged", "합쳐짐"}, "drop-old": {"replaced", "대체됨"}, "drop-new": {"replaced", "대체됨"}, "": {"unknown", "관계 모름"}} {
		h := removedHome(t, decision, "")
		expect(t, decision, h.one()["item_removed"], c[0])
		by, _ := h.total()["removed_item_by"].(map[string]any)
		expect(t, decision+" 집계", fmt.Sprint(by), "map["+c[0]+":map[not_delivered:1]]")
		has(t, decision+" 보고서", h.report(), "- 지금은 지워진 항목이 다루는 사건: 1. "+c[1]+" 1(있는데 전달 안 됨 1). ", "대체된 항목은 내용이 틀려 버린 것일 수 있다")
	}
	// 합쳐진 항목이 다시 버려졌으면 그 내용은 버려진 것이다.
	h := removedHome(t, "merge", "")
	h.item("last-rule", "맨 끝의 글", false)
	h.remove("2026-12-06T00:00:00.000Z", "new-rule", "drop-old", "last-rule")
	expect(t, "합친 뒤 버림", h.one()["item_removed"], "replaced")
}

// lateCommit 은 원장에 등록 줄이 없고 행동 뒤에야 커밋된 뒤 지워진 항목이 있는 데이터 폴더다.
func lateCommit(t *testing.T) auditHome {
	h := correctionHome(t, "")
	h.item("old-rule", "글", false)
	h.commit("2026-12-03T00:00:00Z")
	h.item("new-rule", "남은 글", false)
	h.rows(addRow("2026-12-05T00:00:00.000Z", "new-rule"))
	h.remove("2026-12-05T00:00:01.000Z", "old-rule", "merge", "new-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 old-rule", "")))
	h.confirm("가하나", "old-rule")
	return h
}

// 커밋은 등록보다 늦을 수 있다. 등록 때를 모르는 지워진 항목은 지금 있는 항목과 같이 기준 모름이다.
func TestRemovedItemWithoutARegistrationIsTimeUnknown(t *testing.T) {
	h := lateCommit(t)
	e := h.one()
	expect(t, "갈래", fmt.Sprint(e["bucket"], " ", e["why"], " ", e["item"]), "time_unknown no_registration old-rule")
	// 등록 때를 몰라도 앞서 전달됐으면 있었다.
	h = lateCommit(t)
	h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", "old-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", "old-rule")))
	e = h.one()
	expect(t, "전달됨", fmt.Sprint(e["bucket"], " ", e["item"]), "delivered old-rule")
}

// 있던 기간은 커밋보다 원장의 등록 줄과 은퇴 줄을 먼저 믿는다.
func TestRemovedItemPeriodComesFromTheLedger(t *testing.T) {
	h := lateCommit(t)
	h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"))
	expect(t, "등록 줄", h.one()["bucket"], "not_delivered")

	h = correctionHome(t, "")
	h.item("old-rule", "글", false)
	h.item("new-rule", "남은 글", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "old-rule"), addRow("2026-11-20T00:00:00.000Z", "new-rule"))
	h.commit("2026-11-20T00:00:01Z")
	h.rows(`{"ts":"2026-11-30T00:00:00.000Z","event":"retire","moment":"retire","reason":"x","injected":[{"id":"old-rule"}]}`)
	_ = os.Remove(filepath.Join(h.home, "items", "old-rule.md"))
	h.commit("2026-12-03T00:00:00Z") // 지운 커밋은 행동 뒤다
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 old-rule new-rule", "")))
	h.confirm("가하나", "")
	h.one()
	has(t, "2차", h.input(2), "id: new-rule")
	if strings.Contains(h.input(2), "id: old-rule") {
		t.Error("은퇴 줄보다 뒤의 행동인데 후보에 있다")
	}
}

// 행동 전에 합쳐져 지워졌어도 그 내용은 남은 항목에 살아 있다. 전달받은 옛 글을 어긴 것은 무효가 아니다.
func TestItemMergedBeforeTheActionIsNotVoid(t *testing.T) {
	h := correctionHome(t, "")
	h.item("old-rule", "그때의 글", false)
	h.item("live-rule", "남은 글", false)
	h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"), addRow("2026-11-25T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule"))
	h.commit("2026-11-25T00:00:01Z")
	h.remove("2026-12-01T10:00:30.000Z", "old-rule", "merge", "live-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 live-rule", "old-rule")))
	h.confirm("가하나", "live-rule")
	e := h.one()
	expect(t, "갈래", fmt.Sprint(e["bucket"], " ", e["item"], " ", e["first_void"]), "delivered old-rule <nil>")
}

// 합쳐진 두 필수 항목이 모두 전달됐고 두 답이 하나씩 골랐으면, 한 규칙을 어긴 것이지 답이 갈린 것이 아니다.
func TestMergedMustItemsAreNotSplit(t *testing.T) {
	for decision, want := range map[string]string{"merge": "violated:1 kept:1 split:0", "drop-old": "violated:0 kept:1 split:1"} {
		h := correctionHome(t, "")
		h.item("old-rule", "그때의 글", true)
		h.item("live-rule", "남은 글", true)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"), addRow("2026-11-25T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule", "live-rule"))
		h.commit("2026-11-25T00:00:01Z")
		h.remove("2026-12-05T00:00:00.000Z", "old-rule", decision, "live-rule")
		h.first("s1", strings.Replace(answer(eventJSON("rule_violation", "m2", "m2", "가하나", "old-rule")), `"items":[]`, `"items":[{"id":"old-rule","verdict":"violated"},{"id":"live-rule","verdict":"kept"}]`, 1))
		h.confirm("가하나", "live-rule")
		h.one()
		v := h.total()
		expect(t, decision, fmt.Sprintf("violated:%v kept:%v split:%v", verdict(v, "violated"), verdict(v, "kept"), verdict(v, "split")), want)
	}
}

// 되살리지 못한 것과 이력을 읽지 못한 것은 보고서에도 남는다. 예약 실행의 stderr 는 보는 사람이 없다.
func TestReportWarnsAboutLostItems(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "글", false)
	h.commit("2026-11-25T00:00:00Z")
	h.rows(`{"ts":"2026-11-30T00:00:00.000Z","event":"retire","moment":"retire","reason":"x","injected":[{"id":"never-committed"}]}`)
	h.judge()
	has(t, "못 찾음", h.report(), "> 경고: 지워진 항목 1개는 옛 글을 찾지 못해")
	h = correctionHome(t, "")
	h.judge()
	has(t, "이력 없음", h.report(), "> 경고: 1개 세션은 데이터 폴더의 git 이력을 읽지 못한 채 판정했습니다")
	h = removedHome(t, "merge", "")
	h.judge()
	if out := h.report(); strings.Contains(out, "옛 글을 찾지 못해") || strings.Contains(out, "git 이력") {
		t.Errorf("모두 되살렸는데 경고한다:\n%s", out)
	}
}

// 지웠다가 다시 등록한 항목은 그 사이에는 없었다. 1분 안에 고쳐 다시 등록한 것은 빈 기간이 아니다. 행동(10:01:00)은 두 경우 모두 그 사이에 있다.
func TestReregisteredItemHasAGap(t *testing.T) {
	for retired, want := range map[string]string{"2026-12-01T10:00:10.000Z": "unregistered registered_later", "2026-12-01T10:00:30.000Z": "not_delivered <nil>"} {
		h := correctionHome(t, "")
		h.item("live-rule", "글", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), retireRow(retired, "live-rule"), addRow("2026-12-01T10:01:20.000Z", "live-rule"))
		h.commit("2026-11-20T00:00:01Z")
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 live-rule", "")))
		h.write(filepath.Join(h.fake, "confirm", "가하나"), `{"real":true,"item":"","later_item":"live-rule"}`)
		if want[0] == 'n' {
			h.confirm("가하나", "live-rule")
		}
		e := h.one()
		expect(t, retired, fmt.Sprint(e["bucket"], " ", e["why"]), want)
		if gap := "  없던 때: 2026-12-01 10:00:10 부터 2026-12-01 10:01:20 까지\n"; strings.Contains(h.input(2), gap) != (want[0] == 'u') {
			t.Errorf("%s: 없던 때의 줄이 다르다:\n%s", retired, h.input(2))
		}
	}
}

func retireRow(ts, id string) string {
	return `{"ts":"` + ts + `","event":"retire","moment":"retire","reason":"x","injected":[{"id":"` + id + `"}]}`
}

// 등록 줄 없이 은퇴 줄이 먼저 나오면 그 앞에 언제부터 있었는지 모른다. 다시 등록한 때를 처음으로 보면 "미등록"이 된다.
func TestItemRetiredBeforeAnyRegistrationIsTimeUnknown(t *testing.T) {
	for _, gone := range []bool{true, false} {
		h := correctionHome(t, "")
		h.item("old-rule", "고친 글", false)
		h.item("new-rule", "남은 글", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "new-rule"), retireRow("2026-12-04T00:00:00.000Z", "old-rule"), addRow("2026-12-04T00:00:20.000Z", "old-rule"))
		h.commit("2026-12-04T00:01:00Z")
		if gone {
			h.remove("2026-12-06T00:00:00.000Z", "old-rule", "merge", "new-rule")
		}
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 old-rule", "")))
		h.confirm("가하나", "old-rule")
		e := h.one()
		expect(t, fmt.Sprint("지워짐 ", gone), fmt.Sprint(e["bucket"], " ", e["why"], " ", e["item"]), "time_unknown no_registration old-rule")
	}
}

// 낱말 후보의 자리는 그때 있던 것이 확실한 항목이 먼저 쓴다. 등록 때를 모르는 것은 점수가 높아도 남은 자리에 든다.
func TestCertainRemovedCandidatesComeFirst(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "남은 글", false)
	h.item("sure-rule", "낱말", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), addRow("2026-11-20T00:00:00.000Z", "sure-rule"))
	h.commit("2026-11-20T00:00:01Z")
	var vague []string
	for i := range 21 {
		vague = append(vague, fmt.Sprintf("vague%d-rule", i))
		h.item(vague[i], "겹치는 낱말", false)
	}
	h.commit("2026-12-03T00:00:00Z")
	h.removeAll("2026-12-05T00:00:00.000Z", "live-rule", vague...)
	h.remove("2026-12-05T00:00:01.000Z", "sure-rule", "merge", "live-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "")))
	h.confirm("가하나", "")
	h.one()
	in := h.input(2)
	expect(t, "확실한 것", strings.Count(in, "- id: sure-rule"), "1")
	expect(t, "모르는 것", strings.Count(in, "- id: vague"), "19")
}

// 합쳐진 두 필수 항목이 모두 어김이어도 한 규칙을 어긴 것이라 1로 센다. 판정 줄은 그대로 둔다. 대체된 짝은 다른 규칙이다.
// 표에는 남은 항목으로 센다. 그 id 가 이름 순서로 뒤에 오게 두어, 앞의 것을 그냥 남긴 것과 가른다.
func TestMergedMustItemsAreOneViolation(t *testing.T) {
	for decision, want := range map[string]string{"merge": "1 [z-rule:1]", "drop-old": "2 [old-rule:1 z-rule:1]"} {
		h := correctionHome(t, "")
		h.item("z-rule", "남은 글", true)
		h.item("old-rule", "그때의 글", true)
		h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"), addRow("2026-11-25T00:00:00.000Z", "z-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule", "z-rule"))
		h.commit("2026-11-25T00:00:01Z")
		h.remove("2026-12-05T00:00:00.000Z", "old-rule", decision, "z-rule")
		events := []string{eventJSON("rule_violation", "m2", "m2", "가하나", "old-rule")}
		if decision == "drop-old" {
			events = append(events, eventJSON("rule_violation", "m2", "m2", "나둘", "z-rule"))
		}
		h.first("s1", strings.Replace(answer(events...), `"items":[]`, `"items":[{"id":"old-rule","verdict":"violated"},{"id":"z-rule","verdict":"violated"}]`, 1))
		h.confirm("가하나", "old-rule")
		h.confirm("나둘", "z-rule")
		h.judge()
		r, by := h.incidents(), []string{}
		for _, it := range r.Items {
			if it.Violated > 0 {
				by = append(by, fmt.Sprintf("%s:%d", it.ID, it.Violated))
			}
		}
		slices.Sort(by)
		expect(t, decision, fmt.Sprint(r.Total.Items.Violated, " ", by), want)
		expect(t, decision+" 판정 줄", fmt.Sprint(h.judged()[0].Items), "[{old-rule violated} {z-rule violated}]")
	}
}

// 도중에 모델이 바뀐 세션의 어김은 그 항목의 사건을 한 모델로 가린다. 합쳐진 옛 id 의 사건도 그 항목의 것이다.
func TestModelScopeSeesEventsOfMergedItems(t *testing.T) {
	h := correctionHome(t, "  model_scope:\n    - item: live-rule\n      models: [\"claude-top-*\"]\n")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "세션이름 s1"), byModel(line("a2", "2026-12-01T10:01:00.000Z", "assistant", text("했음")), "claude-mid-1"),
		line("u3", "2026-12-01T10:03:00.000Z", "user", "틀렸다"), byModel(line("a4", "2026-12-01T10:04:00.000Z", "assistant", text("고침")), "claude-top-1"))
	h.item("live-rule", "남은 글", true)
	h.item("old-rule", "그때의 글", true)
	h.rows(addRow("2026-11-25T00:00:00.000Z", "old-rule"), addRow("2026-11-25T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule", "live-rule"))
	h.commit("2026-11-25T00:00:01Z")
	h.remove("2026-12-05T00:00:00.000Z", "old-rule", "merge", "live-rule")
	h.first("s1", strings.Replace(answer(eventJSON("rule_violation", "m2", "m2", "가하나", "old-rule")), `"items":[]`, `"items":[{"id":"old-rule","verdict":"kept"},{"id":"live-rule","verdict":"violated"}]`, 1))
	h.confirm("가하나", "old-rule")
	expect(t, "사건", h.one()["item"], "old-rule")
	v := h.total()
	expect(t, "어김", fmt.Sprint(verdict(v, "violated"), " ", v["out_of_scope_items"]), "0 1")
}

// 커밋 시각은 초로 잘려, 등록과 같은 초의 커밋이 등록 줄보다 앞서 보인다. 그래도 등록이 먼저다.
func TestCommitInTheSecondOfTheRegistration(t *testing.T) {
	later := func(h auditHome) {
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 live-rule", "")))
		h.write(filepath.Join(h.fake, "confirm", "가하나"), `{"real":true,"item":"","later_item":"live-rule"}`)
	}
	h := correctionHome(t, "")
	h.item("live-rule", "글", false)
	h.rows(addRow("2026-12-02T00:00:00.500Z", "live-rule"))
	h.commit("2026-12-02T00:00:00Z")
	later(h)
	e := h.one()
	expect(t, "나중에 등록", fmt.Sprint(e["bucket"], " ", e["why"]), "unregistered registered_later")
	has(t, "2차", h.input(2), "- id: live-rule\n  등록: 2026-12-02 00:00:00\n")

	// again 은 지우고 다시 등록하면서 그때마다 같은 초에 커밋한다.
	again := func(h auditHome, second, retired, added string) {
		h.rows(retireRow(second+retired, "live-rule"))
		_ = os.Remove(filepath.Join(h.home, "items", "live-rule.md"))
		h.commit(second + "Z")
		h.item("live-rule", "고친 글", false)
		h.rows(addRow(added, "live-rule"))
		h.commit(added[:19] + "Z")
	}
	live := func() auditHome {
		h := correctionHome(t, "")
		h.item("live-rule", "글", false)
		h.rows(addRow("2026-11-20T00:00:00.500Z", "live-rule"))
		h.commit("2026-11-20T00:00:00Z")
		return h
	}
	h = live()
	again(h, "2026-12-01T10:00:10", ".200Z", "2026-12-01T10:01:20.500Z")
	later(h)
	e = h.one()
	expect(t, "빈 기간", fmt.Sprint(e["bucket"], " ", e["why"]), "unregistered registered_later")

	// 한 초 안에 지우고 다시 등록한 커밋 둘은 이력의 순서대로 본다. 뒤집으면 다음에 고칠 때까지 없던 것이 된다.
	h = live()
	again(h, "2026-11-21T00:00:00", ".100Z", "2026-11-21T00:00:00.600Z")
	h.rows(retireRow("2026-12-04T23:59:30.000Z", "live-rule"), addRow("2026-12-05T00:00:00.000Z", "live-rule"))
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 live-rule", "")))
	h.confirm("가하나", "live-rule")
	expect(t, "한 초 안의 재등록", h.one()["bucket"], "not_delivered")
}

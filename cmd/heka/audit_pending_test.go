package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hee-develop/heka/internal/item"
	"github.com/hee-develop/heka/internal/ledger"
)

func ledgerRow(ts, event, moment string, ids ...string) string {
	r := ledger.Row{TS: ts, Event: event, Moment: moment}
	for _, id := range ids {
		r.Injected = append(r.Injected, ledger.Injected{ID: id})
	}
	b, _ := json.Marshal(r)
	return string(b)
}

// 대기함에 있던 항목은 받아들인 때(따로 두기, 바꾸기)에 등록된 것이다. 대기 중에는 주입도 조회도 되지 않으므로 없던 것이다.
// 행동은 12월 1일 10:01:00 이다. git 의 커밋은 등록보다 늦을 수 있어 시각을 원장의 줄로 정한다.
func TestAcceptedPendingItemIsRegisteredWhenAccepted(t *testing.T) {
	for _, c := range []struct{ name, pending, accepted, want string }{
		{"행동 뒤에 올라 뒤에 승인", "2026-12-02T00:00:00.000Z", "2026-12-03T00:00:00.000Z", "unregistered registered_later"},
		{"대기 중에 행동", "2026-11-25T00:00:00.000Z", "2026-12-03T00:00:00.000Z", "unregistered registered_later"},
		{"행동 앞에 승인", "2026-11-25T00:00:00.000Z", "2026-11-26T00:00:00.000Z", "not_delivered <nil>"},
	} {
		for _, how := range []string{"keep", "replace"} {
			h := correctionHome(t, "")
			h.item("live-rule", "글", false)
			ids := []string{"live-rule"}
			if how == "replace" {
				ids = append(ids, "former-rule")
			}
			h.rows(ledgerRow(c.pending, "add", "pending", "live-rule"), ledgerRow(c.accepted, "pending", how, ids...))
			h.commit("2026-12-04T00:00:00Z")
			h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 live-rule", "")))
			if c.want[0] == 'n' {
				h.confirm("가하나", "live-rule")
			} else {
				h.write(filepath.Join(h.fake, "confirm", "가하나"), `{"real":true,"item":"","later_item":"live-rule"}`)
			}
			e := h.one()
			expect(t, c.name+" "+how, fmt.Sprint(e["bucket"], " ", e["why"]), c.want)
			_, later, _ := strings.Cut(h.input(2), "\n[나중에 등록된 항목]\n")
			expect(t, c.name+" "+how+": 나중 목록", strings.Contains(later, "id: live-rule"), fmt.Sprint(c.want[0] == 'u'))
		}
	}
}

// 대기함의 항목으로 바꾸면 옛 항목은 은퇴 줄 없이 지워진다. 그 줄이 옛 항목이 지워지고 대체된 때다.
func TestItemReplacedByAPendingOne(t *testing.T) {
	for accepted, want := range map[string]string{"2026-12-02T00:00:00.000Z": "not_delivered old-rule replaced", "2026-11-28T00:00:00.000Z": "unregistered <nil> <nil>"} {
		h := correctionHome(t, "")
		h.item("old-rule", "그때의 글", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "old-rule"))
		h.commit("2026-11-20T00:00:01Z")
		_ = os.Remove(filepath.Join(h.home, "items", "old-rule.md"))
		h.item("live-rule", "새 글", false)
		h.rows(ledgerRow(accepted, "pending", "replace", "live-rule", "old-rule"))
		h.commit("2026-12-04T00:00:00Z")
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 old-rule", "")))
		h.confirm("가하나", "")
		if want[0] == 'n' {
			h.confirm("가하나", "old-rule")
		}
		e := h.one()
		expect(t, accepted, fmt.Sprint(e["bucket"], " ", e["item"], " ", e["item_removed"]), want)
	}
}

// 상한에 걸려 넣지 못한 지워진 후보가 있으면 그 수가 원장과 근거 파일에 남고, 그런 사건의 수가 보고서에 보인다.
func TestCutCandidatesAreRecorded(t *testing.T) {
	for n, want := range map[int]string{7: "2", 5: "<nil>"} {
		h := correctionHome(t, "")
		h.item("live-rule", "남은 글", false)
		for i := range n + 1 {
			h.item(fmt.Sprintf("word%d", i), "겹치는 낱말", false)
			h.rows(addRow("2026-11-20T00:00:00.000Z", fmt.Sprintf("word%d", i)))
		}
		h.commit("2026-11-20T00:00:01Z")
		for i := range n + 1 {
			h.remove("2026-12-05T00:00:00.000Z", fmt.Sprintf("word%d", i), "merge", "live-rule")
		}
		h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", fmt.Sprintf("word%d", n))) // 전달된 것은 자리와 상관없이 들어 잘린 것이 아니다
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "")))
		h.confirm("가하나", "")
		expect(t, "원장", h.one()["removed_cut"], want)
		ev, _ := filepath.Glob(filepath.Join(h.home, "audits", "evidence", "*.json"))
		expect(t, "근거 파일", len(ev), "1")
		expect(t, "근거의 칸", strings.Contains(h.read(ev[0]), `"removed_cut": 2`), fmt.Sprint(n == 7))
		found := map[bool]string{true: "1", false: "0"}[n == 7]
		expect(t, "집계", h.total()["removed_cut_events"], found)
		has(t, "보고서", h.report(), "- 지워진 후보가 상한에 걸려 잘린 것: "+found)
	}
}

// 틀렸거나 낡았다는 표시가 풀리지 않은 항목의 사건과 어김은 갈래에서 빼지 않고 곁에 수를 보인다.
func TestFlaggedItemsAreCountedAside(t *testing.T) {
	flag := func(h auditHome, why string) string {
		it, err := item.Parse(filepath.Join(h.home, "items", "live-rule.md"))
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(ledger.Row{TS: "2026-12-06T00:00:00.000Z", Event: "flag", Moment: "flag", Injected: []ledger.Injected{{ID: "live-rule", Hash: it.Hash, Why: why}}})
		return string(b)
	}
	auto := "등록 판정: new-rule 기준으로 낡음 — 까닭"
	for name, c := range map[string]struct {
		do   func(h auditHome)
		want string
	}{
		"표시 없음":        {func(h auditHome) {}, "0 0"},
		"사람이나 AI 의 표시": {func(h auditHome) { h.rows(flag(h, "낡았다")) }, "1 1"},
		"표시 뒤에 고침": {func(h auditHome) {
			h.rows(flag(h, "낡았다"))
			h.item("live-rule", "고친 글", true)
		}, "0 0"},
		"등록 판정의 표시": {func(h auditHome) { h.rows(flag(h, auto)) }, "1 1"},
		"검토에서 따로 둠": {func(h auditHome) {
			h.rows(flag(h, auto), ledgerRow("2026-12-07T00:00:00.000Z", "review", "keep", "new-rule", "live-rule"))
		}, "0 0"},
		"다른 짝을 따로 둠": {func(h auditHome) {
			h.rows(flag(h, auto), ledgerRow("2026-12-07T00:00:00.000Z", "review", "keep", "other-rule", "live-rule"))
		}, "1 1"},
		"따로 둔 뒤 다시 표시": {func(h auditHome) {
			h.rows(ledgerRow("2026-12-05T00:00:00.000Z", "review", "keep", "new-rule", "live-rule"), flag(h, "낡았다"))
		}, "1 1"},
	} {
		h := correctionHome(t, "")
		h.item("live-rule", "글", true)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "live-rule"))
		h.commit("2026-11-20T00:00:01Z")
		h.first("s1", strings.Replace(answer(eventJSON("rule_violation", "m2", "m2", "가하나", "live-rule")), `"items":[]`, `"items":[{"id":"live-rule","verdict":"violated"}]`, 1))
		h.confirm("가하나", "live-rule")
		h.judge()
		c.do(h) // 표시는 판정한 뒤에 달려도 집계에 보인다
		v := h.total()
		expect(t, name, fmt.Sprint(v["flagged_item"], " ", v["flagged_violated"]), c.want)
		expect(t, name+": 갈래는 그대로", fmt.Sprint(v["delivered"], " ", verdict(v, "violated")), "1 1")
		line := "- 풀리지 않은 표시가 달린 항목: 사건 " + strings.Fields(c.want)[0]
		if c.want == "1 1" {
			line += "(전달됐는데 위반 1), 필수 항목의 어김 1."
		}
		has(t, name+": 보고서", h.report(), line)
	}
}

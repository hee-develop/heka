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
		expect(t, accepted+": 후보", strings.Contains(h.input(2), "id: old-rule"), fmt.Sprint(want[0] == 'n')) // 지운 커밋은 두 경우 모두 행동 뒤다
	}
}

// 같은 id 로 바꾼 것은 지운 것이 아니라 글을 고친 것이다. 지운 것으로 보면 그 뒤로 없던 것이 된다.
func TestReplaceWithTheSameIDIsAnEdit(t *testing.T) {
	for _, later := range []string{"지금도 있음", "나중에 지움", "나중에 다시 등록"} {
		h := correctionHome(t, "")
		h.item("live-rule", "다른 글", false)
		h.item("same-rule", "글", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "same-rule"), ledgerRow("2026-11-25T00:00:00.000Z", "add", "pending", "same-rule"), ledgerRow("2026-11-26T00:00:00.000Z", "pending", "replace", "same-rule", "same-rule"))
		h.commit("2026-11-20T00:00:01Z")
		removed := "<nil>"
		switch later {
		case "나중에 지움":
			h.remove("2026-12-05T00:00:00.000Z", "same-rule", "", "live-rule")
			removed = "unknown"
		case "나중에 다시 등록":
			h.rows(retireRow("2026-12-05T00:00:00.000Z", "same-rule"), addRow("2026-12-05T00:00:10.000Z", "same-rule"))
		}
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 same-rule", "")))
		h.confirm("가하나", "same-rule")
		e := h.one()
		expect(t, later, fmt.Sprint(e["bucket"], " ", e["item"], " ", e["item_removed"]), "not_delivered same-rule "+removed)
	}
}

// 조건이 맞지 않는 항목은 낱말 후보의 자리를 쓰지 않는다. 쓰면 맞는 항목이 밀려나 "후보 없음"이 된다. 지금 있는 항목도 같다.
func TestUnfitItemsDoNotTakeCandidateSlots(t *testing.T) {
	for _, gone := range []bool{true, false} {
		h := correctionHome(t, "")
		h.item("live-rule", "남은 글", false)
		h.itemWith("fit", "personal", "")
		ids := []string{"fit"}
		for i := range 21 {
			id := fmt.Sprintf("other%02d", i)
			h.itemWith(id, "personal", "when:\n  repo: elsewhere\n")
			ids = append(ids, id)
		}
		for i, id := range ids {
			p, word := filepath.Join(h.home, "items", id+".md"), "겹치는 낱말"
			if i == 0 {
				word = "낱말" // 조건 밖의 것보다 점수가 낮다
			}
			h.write(p, strings.Replace(h.read(p), id+" 의 주입문", word, 1))
			h.rows(addRow("2026-11-20T00:00:00.000Z", id))
		}
		h.commit("2026-11-20T00:00:01Z")
		if gone {
			h.removeAll("2026-12-05T00:00:00.000Z", "live-rule", ids...)
		}
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "")))
		h.confirm("가하나", "fit")
		e := h.one()
		expect(t, fmt.Sprint("지워짐 ", gone), fmt.Sprint(e["bucket"], " ", e["item"], " ", e["removed_cut"], " ", e["unfit_candidates"]), "not_delivered fit <nil> 21")
	}
}

// 나중에 등록된 항목과 이미 전달된 항목은 점수가 더 높아도 그때 있던 항목의 낱말 자리를 쓰지 않는다.
func TestLaterAndDeliveredItemsDoNotTakeSlots(t *testing.T) {
	for _, kind := range []string{"나중에 등록", "이미 전달"} {
		for _, gone := range []bool{false, true} {
			name := fmt.Sprint(kind, " 지워짐 ", gone)
			h := correctionHome(t, "")
			h.item("live-rule", "남은 글", false)
			h.item("fit", "낱말", false)
			h.rows(addRow("2026-11-20T00:00:00.000Z", "fit"))
			var ids []string
			at := map[string]string{"나중에 등록": "2026-12-02T00:00:00.000Z", "이미 전달": "2026-11-20T00:00:00.000Z"}[kind]
			for i := range 22 {
				ids = append(ids, fmt.Sprintf("word%02d", i))
				h.item(ids[i], "겹치는 낱말", false)
				h.rows(addRow(at, ids[i]))
			}
			h.commit("2026-12-02T00:00:01Z")
			if kind == "이미 전달" {
				h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", ids...))
			}
			if gone {
				h.removeAll("2026-12-05T00:00:00.000Z", "live-rule", append(ids, "fit")...)
			}
			h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "")))
			h.confirm("가하나", "fit")
			e := h.one()
			expect(t, name, fmt.Sprint(e["bucket"], " ", e["item"]), "not_delivered fit")
			then, later, _ := strings.Cut(h.input(2), "\n[나중에 등록된 항목]\n")
			shown, cut := "0 0", "<nil>"
			switch {
			case kind == "이미 전달":
				shown = "22 0" // 전달된 것은 상한과 상관없이 모두 든다
			case !gone:
				shown, cut = "0 5", "17"
			}
			expect(t, name+": 목록", fmt.Sprint(strings.Count(then, "- id: word"), " ", strings.Count(later, "- id: word")), shown)
			expect(t, name+": 잘린 수", fmt.Sprint(e["later_cut"], " ", e["then_cut"], " ", e["removed_cut"]), cut+" <nil> <nil>")
			v := h.total()
			n := map[bool]string{true: "0", false: "1"}[cut == "<nil>"]
			expect(t, name+": 집계", fmt.Sprint(v["later_cut_events"], " ", v["then_cut_events"], " ", v["removed_cut_events"]), n+" 0 0")
			has(t, name+": 보고서", h.report(), "- 낱말 후보가 상한에 걸려 잘린 것: 그때 있던 항목 0, 지워진 항목 0, 나중에 등록된 항목 "+n)
		}
	}
}

// 지금 있는 항목 쪽에서 잘린 수도 원장과 근거 파일에 남는다.
func TestCutLiveCandidatesAreRecorded(t *testing.T) {
	h := correctionHome(t, "  candidates: 2\n")
	for i := range 5 {
		id := fmt.Sprintf("word%02d", i)
		h.item(id, "겹치는 낱말", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", id))
	}
	h.commit("2026-11-20T00:00:01Z")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "")))
	h.confirm("가하나", "")
	expect(t, "원장", h.one()["then_cut"], "3")
	ev, _ := filepath.Glob(filepath.Join(h.home, "audits", "evidence", "*.json"))
	has(t, "근거 파일", h.read(ev[0]), `"then_cut": 3`)
	expect(t, "집계", h.total()["then_cut_events"], "1")
}

// 같은 사건으로 합치면 잘린 수는 큰 쪽을 남긴다.
func TestMergedEventsKeepTheLargerCut(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "남은 글", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:30.000Z", "s1", "", "live-rule"))
	var ids []string
	for i := range 23 {
		ids = append(ids, fmt.Sprintf("word%02d", i))
		h.item(ids[i], "겹치는 낱말", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", ids[i]))
	}
	h.commit("2026-11-20T00:00:01Z")
	h.removeAll("2026-12-05T00:00:00.000Z", "live-rule", ids...)
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", "live-rule"), eventJSON("rule_violation", "m2", "m2", "나둘 겹치는 낱말", "live-rule")))
	h.confirm("가하나", "live-rule")
	h.confirm("나둘", "live-rule")
	expect(t, "잘린 수", h.one()["removed_cut"], "3")
}

// 상한에 걸려 넣지 못한 지워진 후보가 있으면 그 수가 원장과 근거 파일에 남고, 그런 사건의 수가 보고서에 보인다.
func TestCutCandidatesAreRecorded(t *testing.T) {
	for n, want := range map[int]string{22: "2", 20: "<nil>"} {
		h := correctionHome(t, "")
		h.item("live-rule", "남은 글", false)
		var ids []string
		for i := range n + 1 {
			ids = append(ids, fmt.Sprintf("word%02d", i))
			h.item(ids[i], "겹치는 낱말", false)
			h.rows(addRow("2026-11-20T00:00:00.000Z", ids[i]))
		}
		h.commit("2026-11-20T00:00:01Z")
		h.removeAll("2026-12-05T00:00:00.000Z", "live-rule", ids...)
		h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", ids[n])) // 전달된 것은 자리와 상관없이 들어 잘린 것이 아니다
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "")))
		h.confirm("가하나", "")
		expect(t, "원장", h.one()["removed_cut"], want)
		ev, _ := filepath.Glob(filepath.Join(h.home, "audits", "evidence", "*.json"))
		expect(t, "근거 파일", len(ev), "1")
		expect(t, "근거의 칸", strings.Contains(h.read(ev[0]), `"removed_cut": 2`), fmt.Sprint(n == 22))
		found := map[bool]string{true: "1", false: "0"}[n == 22]
		expect(t, "집계", h.total()["removed_cut_events"], found)
		has(t, "보고서", h.report(), "- 낱말 후보가 상한에 걸려 잘린 것: 그때 있던 항목 0, 지워진 항목 "+found+", ")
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

// 옛 id 의 사건은 그것이 합쳐져 남은 항목에 달린 표시로도 센다. 대체된 것은 내용이 다를 수 있어 따르지 않는다.
func TestFlagOnTheMergedItemCoversTheOldID(t *testing.T) {
	for decision, want := range map[string]string{"merge": "1 1", "drop-old": "0 0"} {
		h := correctionHome(t, "")
		h.item("live-rule", "남은 글", true)
		h.item("old-rule", "그때의 글", true)
		h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), addRow("2026-11-20T00:00:00.000Z", "old-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule"))
		h.commit("2026-11-20T00:00:01Z")
		h.remove("2026-12-05T00:00:00.000Z", "old-rule", decision, "live-rule")
		h.first("s1", strings.Replace(answer(eventJSON("rule_violation", "m2", "m2", "가하나", "old-rule")), `"items":[]`, `"items":[{"id":"old-rule","verdict":"violated"}]`, 1))
		h.confirm("가하나", "old-rule")
		expect(t, decision, h.one()["item"], "old-rule")
		h.rows(ledgerRow("2026-12-06T00:00:00.000Z", "flag", "flag", "live-rule"))
		v := h.total()
		expect(t, decision, fmt.Sprint(v["flagged_item"], " ", v["flagged_violated"]), want)
	}
}

// 항목을 읽지 못하면 표시가 풀렸는지 모른다. 0 으로 보이면 표시가 없는 것과 가려지지 않는다.
func TestUnreadableItemsLeaveFlagsUnknown(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "글", false)
	h.commit("2026-11-20T00:00:01Z")
	h.judge()
	for _, p := range []string{filepath.Join(h.home, "items", "live-rule.md"), filepath.Join(h.home, "items")} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		out, raw := h.report(), h.raw()
		if err := os.Chmod(p, st.Mode()); err != nil {
			t.Fatal(err)
		}
		has(t, p, out, "- 풀리지 않은 표시가 달린 항목: 모름\n", "> 경고: 항목을 읽지 못해")
		expect(t, p, raw["flags_unknown"], "true")
	}
	expect(t, "읽음", h.raw()["flags_unknown"], "<nil>")
}

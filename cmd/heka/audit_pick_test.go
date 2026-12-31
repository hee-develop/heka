package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// picked 는 사건에 남은 뽑힌 항목의 출처다. 목록, 까닭, 순번, 상한의 순서다.
func picked(e map[string]any) string {
	return fmt.Sprint(e["item"], " ", e["item_list"], " ", e["item_via"], " ", e["item_rank"], " ", e["item_limit"])
}

// wordHome 은 낱말만 겹치는 항목 word00 부터 word05 까지를 at 에 등록한 것이다. 점수가 같아 id 순이다.
// aaa 는 조건이 맞지 않아 낱말 후보의 순번에 들지 않는다.
func wordHome(t *testing.T, extra, at string) (auditHome, []string) {
	h := correctionHome(t, extra)
	h.itemWith("aaa", "personal", "when:\n  repo: elsewhere\n")
	p := filepath.Join(h.home, "items", "aaa.md")
	h.write(p, strings.Replace(h.read(p), "aaa 의 주입문", "겹치는 낱말", 1))
	h.rows(addRow("2026-11-20T00:00:00.000Z", "aaa"))
	var ids []string
	for i := range 6 {
		ids = append(ids, fmt.Sprintf("word%02d", i))
		h.item(ids[i], "겹치는 낱말", false)
		h.rows(addRow(at, ids[i]))
	}
	return h, ids
}

// 2차가 고른 항목이 어느 목록에 무슨 까닭으로 들었는지, 낱말 점수로 든 것이면 몇 번째였는지를 원장과 근거 파일에 남긴다.
func TestPickedItemOriginIsRecorded(t *testing.T) {
	const before, after = "2026-11-20T00:00:00.000Z", "2026-12-02T00:00:00.000Z"
	for _, c := range []struct{ name, at, desc, item, want string }{
		{"낱말 점수", before, "", "word03", "word03 then words 4 4"},
		{"전달됨", before, "", "word05", "word05 then delivered <nil> <nil>"},
		{"주제어", before, " word05", "word05", "word05 then about <nil> <nil>"},
		{"지워진 항목", before, "", "word03", "word03 removed words 4 20"},
		{"나중에 등록", after, "", "word01", "word01 later words 2 5"},
		{"고른 것 없음", before, "", "", "<nil> <nil> <nil> <nil> <nil>"},
	} {
		h, ids := wordHome(t, "  candidates: 4\n", c.at)
		if c.name == "지워진 항목" {
			h.item("live-rule", "남은 글", false)
		}
		h.commit("2026-12-02T00:00:01Z")
		if c.name == "전달됨" {
			h.rows(hookRow("2026-12-01T10:00:30.000Z", "s1", "", c.item))
		}
		if c.name == "지워진 항목" {
			h.removeAll("2026-12-05T00:00:00.000Z", "live-rule", ids...)
		}
		first := ""
		if c.name == "전달됨" {
			first = c.item // 1차는 전달된 항목만 본다
		}
		h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말"+c.desc, first)))
		if c.at == after {
			h.write(filepath.Join(h.fake, "confirm", "가하나"), fmt.Sprintf(`{"real":true,"item":"","later_item":%q}`, c.item))
		} else {
			h.confirm("가하나", c.item)
		}
		e := h.one()
		ev, _ := filepath.Glob(filepath.Join(h.home, "audits", "evidence", "*.json"))
		expect(t, c.name, picked(e), c.want)
		expect(t, c.name+": 근거 파일", strings.Contains(h.read(ev[0]), `"item_via"`), fmt.Sprint(e["item_via"] != nil))
	}
}

// 합쳐진 짝을 하나씩 골라 사건의 항목이 1차의 것이 되어도, 출처는 2차가 고른 항목의 것이다.
func TestPickedOriginFollowsTheSecondAnswer(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "겹치는 낱말", false)
	h.item("old-rule", "그때의 글", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), addRow("2026-11-20T00:00:00.000Z", "old-rule"), hookRow("2026-12-01T10:00:10.000Z", "s1", "", "old-rule"))
	h.commit("2026-11-20T00:00:01Z")
	h.remove("2026-12-05T00:00:00.000Z", "old-rule", "merge", "live-rule")
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나 겹치는 낱말", "old-rule")))
	h.confirm("가하나", "live-rule")
	expect(t, "출처", picked(h.one()), "old-rule then words 1 20")
}

// 집계는 다루는 항목이 뽑힌 까닭별 수와 상한의 마지막 4분의 1에서 나온 수를 보인다. 칸이 없던 때의 줄은 "기록 없음"이고 다른 수는 같다.
func TestPickOriginIsAggregated(t *testing.T) {
	h, _ := wordHome(t, "  candidates: 4\n", "2026-11-20T00:00:00.000Z")
	h.item("sent", "글", false)
	h.item("named", "글", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "sent"), addRow("2026-11-20T00:00:00.000Z", "named"), hookRow("2026-12-01T10:00:30.000Z", "s1", "", "sent"))
	h.commit("2026-11-20T00:00:01Z")
	var events []string
	for _, c := range [][3]string{{"가하나", " 겹치는 낱말", "word02"}, {"나둘", " 겹치는 낱말", "word03"}, {"다셋", "", "sent"}, {"라넷", " named", "named"}, {"마다섯", "", ""}} { // 끝의 것은 다루는 항목이 없어 까닭을 세지 않는다
		first := "" // 1차는 전달된 항목만 본다
		if c[2] == "sent" {
			first = c[2]
		}
		events = append(events, eventJSON("user_correction", "m3", "m2", c[0]+c[1], first))
		h.confirm(c[0], c[2])
	}
	h.first("s1", answer(events...))
	h.judge()
	v := h.total()
	expect(t, "까닭", v["item_via"], "map[about:1 delivered:1 words:2]")
	expect(t, "상한 가까이", v["item_near_limit"], "1") // 상한 4의 3번째는 아니고 4번째는 맞다
	for _, k := range []string{"then_cut_events", "removed_cut_events", "later_cut_events"} {
		expect(t, k, v[k], "<nil>")
	}
	report := h.report()
	has(t, "보고서", report, "- 2차가 고른 항목이 후보에 든 까닭: 전달됨 1, 주제어 1, 낱말 점수 2(그중 상한의 마지막 4분의 1에서 1), 기록 없음 0.")
	expect(t, "잘린 수 줄", strings.Contains(report, "상한에 걸려 잘린"), "false")

	// 옛 줄: 새 칸을 지운다.
	p := filepath.Join(h.home, "ledger")
	files, _ := filepath.Glob(filepath.Join(p, "*.jsonl"))
	stripped := 0
	for _, f := range files {
		var out []string
		for _, l := range strings.Split(strings.TrimRight(h.read(f), "\n"), "\n") {
			var row map[string]any
			if err := json.Unmarshal([]byte(l), &row); err != nil {
				t.Fatal(err)
			}
			if sj, ok := row["session_judge"].(map[string]any); ok {
				for _, e := range sj["events"].([]any) {
					for _, k := range []string{"item_list", "item_via", "item_rank", "item_limit"} {
						delete(e.(map[string]any), k)
					}
					stripped++
				}
			}
			b, _ := json.Marshal(row)
			out = append(out, string(b))
		}
		if err := os.WriteFile(f, []byte(strings.Join(out, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	expect(t, "지운 사건", stripped, "5")
	old := h.total()
	expect(t, "옛 줄의 까닭", old["item_via"], "map[unrecorded:4]")
	expect(t, "옛 줄의 상한 가까이", old["item_near_limit"], "0")
	for _, m := range []map[string]any{v, old} {
		maps.DeleteFunc(m, func(k string, _ any) bool { return k == "item_via" || k == "item_near_limit" })
	}
	expect(t, "다른 수", fmt.Sprint(old), fmt.Sprint(v))
	has(t, "옛 줄의 보고서", h.report(), "낱말 점수 0(그중 상한의 마지막 4분의 1에서 0), 기록 없음 4.")
}

// 같은 사건으로 합치면 그때 있던 지금 항목의 잘린 수도 큰 쪽을 남긴다.
func TestMergedEventsKeepTheLargerThenCut(t *testing.T) {
	h := correctionHome(t, "")
	h.item("live-rule", "남은 글", false)
	h.rows(addRow("2026-11-20T00:00:00.000Z", "live-rule"), hookRow("2026-12-01T10:00:30.000Z", "s1", "", "live-rule"))
	for i := range 23 {
		id := fmt.Sprintf("word%02d", i)
		h.item(id, "겹치는 낱말", false)
		h.rows(addRow("2026-11-20T00:00:00.000Z", id))
	}
	h.commit("2026-11-20T00:00:01Z")
	// 앞의 사건(교정)은 잘린 것이 없고, 거기에 합쳐지는 뒤의 사건(위반)에만 있다.
	h.first("s1", answer(eventJSON("user_correction", "m3", "m2", "가하나", "live-rule"), eventJSON("rule_violation", "m2", "m2", "나둘 겹치는 낱말", "live-rule")))
	h.confirm("가하나", "live-rule")
	h.confirm("나둘", "live-rule")
	expect(t, "잘린 수", h.one()["then_cut"], "3")
}

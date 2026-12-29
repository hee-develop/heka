package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hook 은 훅 하나를 실제로 부른다. 세션 상태와 원장의 줄이 훅이 쓰는 그대로 남는다.
func (h auditHome) hook(event, id, transcript, cwd string) {
	h.t.Helper()
	in := fmt.Sprintf(`{"hook_event_name":%q,"session_id":%q,"transcript_path":%q,"cwd":%q,"prompt":"말","source":"startup"}`, event, id, transcript, cwd)
	if code, _, errb := runCmdIn(in, "hook"); code != 0 {
		h.t.Fatal(errb)
	}
}

func (h auditHome) excluded(kind string) any {
	return h.raw()["excluded"].(map[string]any)[kind]
}

// unread 는 원장에만 있고 기록 파일이 없는 세션이다. 프롬프트는 하루의 10시부터 1분마다 하나씩이다.
func (h auditHome) unread(id, date string, prompts int) {
	h.write(filepath.Join(h.home, "sessions", id+".json"), fmt.Sprintf(`{"transcript":%q}`, filepath.Join(h.fake, "projects", "-work", id+".jsonl")))
	for i := range prompts {
		h.rows(hookRow(fmt.Sprintf("%sT10:%02d:00.000Z", date, i), id, ""))
	}
}

// typed 는 사람이 친 말의 이력 한 줄이다. ms 는 그 날 10시의 시각이다.
func typed(id string, ms int64) string {
	return fmt.Sprintf(`{"display":"말","timestamp":%d,"project":"/work","sessionId":%q}`, ms, id)
}

const (
	nov30 = 1795946400000 // 2026-11-29T10:00:00Z
	dec05 = nov30 + 6*86400000
)

// 기록을 저장하지 않는 비대화형 실행은 사람이 친 말의 이력에 없다. 이력이 그때를 덮을 때만 그렇게 본다.
func TestAutomatedRunsAreNotUnreadable(t *testing.T) {
	history := func(lines ...string) string { return strings.Join(lines, "\n") + "\n" }
	covers := history(typed("a", nov30), typed("b", dec05))
	for _, c := range []struct {
		name, history string
		prompts       int
		want          string // 자동 실행, 읽기 실패, 그중 프롬프트 1번 이하
	}{
		{"이력에 없음", covers, 1, "1 0 0"},
		{"이력에 있음", history(typed("a", nov30), typed("p1", nov30+2*86400000), typed("b", dec05)), 1, "0 1 1"},
		{"이력이 없음", "", 1, "0 1 1"},
		{"이력이 그 앞에서 끝남", history(typed("a", nov30), typed("b", nov30+1)), 1, "0 1 1"},
		{"이력이 그 뒤에 시작함", history(typed("b", dec05)), 1, "0 1 1"},
		{"이력의 칸 이름이 바뀜", strings.ReplaceAll(covers, "sessionId", "session"), 1, "0 1 1"},
		{"여러 번 말함", covers, 3, "0 1 0"},
	} {
		h := newAuditHome(t, "")
		h.simple("s1", "2026-12-01")
		h.unread("p1", "2026-12-01", c.prompts)
		if c.history != "" {
			h.write(filepath.Join(h.fake, "history.jsonl"), c.history)
		}
		tot := h.total()
		expect(t, c.name, fmt.Sprint(h.excluded("automated"), " ", tot["unreadable"], " ", tot["unreadable_one_prompt"]), c.want)
	}
	// 도구가 만든 프롬프트뿐인 세션은 사람과의 대화가 아니다.
	h := newAuditHome(t, "")
	h.unread("p1", "2026-12-01", 0)
	h.rows(strings.Replace(hookRow("2026-12-01T10:00:00.000Z", "p1", ""), `"event"`, `"tool_made":true,"event"`, 1))
	expect(t, "도구가 만든 프롬프트", fmt.Sprint(h.excluded("automated"), h.total()["unreadable"]), "1 0")
}

func TestUnreadableWarningShowsOnePromptSessions(t *testing.T) {
	h := newAuditHome(t, "")
	h.unread("p1", "2026-12-01", 1)
	h.unread("p2", "2026-12-01", 2)
	_, out, _ := runCmd("incidents")
	if !strings.Contains(out, "읽지 못한 세션이 2개") || !strings.Contains(out, "프롬프트가 한 번 이하인 것이 1개") {
		t.Error(out)
	}
}

// 판정 명령이 환경 변수를 지우고 기록도 저장하지 않으면, 기록 안의 작업 폴더는 볼 수 없다.
func TestUnsavedJudgeRunsAreExcluded(t *testing.T) {
	judgeCwd := filepath.Join(os.TempDir(), "heka-judge-cwd")
	for name, folder := range map[string]string{
		"기록 경로로":      strings.NewReplacer("/", "-", ".", "-").Replace(judgeCwd),
		"적어 둔 작업 폴더로": "-shortened-0a1b",
	} {
		h := newAuditHome(t, "  settle: 1ns\n")
		p := filepath.Join(h.fake, "projects", folder, "p1.jsonl")
		cwd := judgeCwd
		if name == "기록 경로로" {
			cwd = "/elsewhere"
		}
		h.hook("SessionStart", "p1", p, cwd)
		h.hook("UserPromptSubmit", "p1", p, cwd)
		expect(t, name, fmt.Sprint(h.excluded("judge_runs"), h.total()["targets"]), "1 0")
	}
	// 이름이 비슷할 뿐인 폴더는 빼지 않는다.
	h := newAuditHome(t, "  settle: 1ns\n")
	p := filepath.Join(h.fake, "projects", "-work-heka-judge-cwd-notes", "p1.jsonl")
	h.hook("UserPromptSubmit", "p1", p, "/work/heka-judge-cwd-notes")
	expect(t, "비슷한 이름", fmt.Sprint(h.excluded("judge_runs"), h.total()["targets"]), "0 1")
}

func TestTalkWithoutKnownPathOrFormatIsUnreadable(t *testing.T) {
	bad := func(name string, h auditHome) {
		t.Helper()
		code, out, _ := runCmd("judge-sessions")
		tot := h.total()
		expect(t, name, fmt.Sprint(tot["targets"], tot["unreadable"]), "1 1")
		if code == 0 || !strings.Contains(out, "> 경고") {
			t.Errorf("%s: 종료 코드 %d\n%s", name, code, out)
		}
	}
	event := func(name string) string {
		return strings.Replace(hookRow("2026-12-01T10:02:00.000Z", "s1", ""), "UserPromptSubmit", name, 1)
	}
	for _, agent := range []string{"PreToolUse", "Stop", ""} { // 에이전트 쪽 줄은 훅이 할 일이 있을 때만 남으므로 없을 수 있다
		h := newAuditHome(t, "")
		h.simple("s1", "2026-12-01")
		if agent != "" {
			h.rows(event(agent))
		}
		os.RemoveAll(filepath.Join(h.home, "sessions"))
		bad("경로 모름 "+agent, h)
	}
	// 에이전트의 줄은 있으나 칸의 형식이 바뀌었다.
	for _, c := range [][2]string{{`"type":"text"`, `"type":"output_text"`}, {`"content":[`, `"parts":[`}} {
		h := newAuditHome(t, "")
		h.simple("s1", "2026-12-01")
		p := filepath.Join(h.fake, "projects", "s1.jsonl")
		b, _ := os.ReadFile(p)
		h.write(p, strings.Replace(string(b), c[0], c[1], 1))
		bad("형식 바뀜 "+c[1], h)
	}
	// 턴을 끝낸 줄이 원장에 있으면 에이전트가 답한 것이다.
	h := newAuditHome(t, "")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "말"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""), event("Stop"))
	bad("에이전트의 줄을 모름", h)

	// 정말 답이 없는 세션과, 말한 적 없이 도구 훅의 줄만 있는 경로 모르는 세션은 제외다.
	h = newAuditHome(t, "")
	h.session("s1", line("u1", "2026-12-01T10:00:00.000Z", "user", "말"))
	h.rows(hookRow("2026-12-01T10:00:00.500Z", "s1", ""), strings.Replace(event("PreToolUse"), "s1", "made-up", 1))
	expect(t, "제외", fmt.Sprint(h.excluded("empty"), h.excluded("no_path"), h.total()["targets"]), "1 1 0")
}

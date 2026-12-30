package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func runCmdIn(stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := runIn(args, strings.NewReader(stdin), &out, &errb)
	return code, out.String(), errb.String()
}

// 이 구역이 잘못돼도 훅은 돈다. 쓰는 명령만 멈춘다.
func TestBadSessionJudgeConfigDoesNotStopHooks(t *testing.T) {
	for _, bad := range []string{"{timeout: 다섯}", "{min_coverage: 900}", "[1, 2]", "{command: {a: b}}",
		"{model_scope: some-rule}", "{model_scope: [{item: some-rule}]}", "{model_scope: [{models: [a]}]}", "{model_scope: [{item: some-rule, models: a}]}",
		`{model_scope: [{item: some-rule, models: [""]}]}`, `{model_scope: [{item: some-rule, models: ["a["]}]}`,
		"{model_scope: [{item: some-rule, models: [a]}, {item: some-rule, models: [b]}]}"} {
		home := newHome(t)
		h := auditHome{t, home, t.TempDir()}
		h.write(filepath.Join(home, "config.yaml"), "global_scopes: [personal]\nsession_judge: "+bad+"\n")
		h.item("start-rule", "시작할 때 받는 규칙", true)
		_, out, _ := runCmdIn(`{"hook_event_name":"SessionStart","session_id":"s","cwd":"/x","source":"startup"}`, "hook")
		if !strings.Contains(out, "시작할 때 받는 규칙") {
			t.Errorf("%s: 훅의 출력 = %q", bad, out)
		}
		for _, args := range [][]string{{"judge-sessions"}, {"judge-sessions", "--dry-run"}, {"incidents"}} {
			if code, _, errb := runCmd(args...); code != 1 || !strings.Contains(errb, "session_judge") {
				t.Errorf("%s %v = %d %q", bad, args, code, errb)
			}
		}
	}
}

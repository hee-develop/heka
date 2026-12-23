package register

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// repoHome 은 데이터 폴더를 git 저장소로 만든다. 전역·시스템 설정은 끊고 이름과 메일은 저장소 설정에 지어낸 값을 넣는다.
func repoHome(t *testing.T, e Env) func(args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 이 없음")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", e.Home}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimRight(string(out), "\n")
	}
	git("init", "-q")
	git("config", "user.name", "시험")
	git("config", "user.email", "test@example.invalid")
	return git
}

func put(t *testing.T, e Env, rel, body string) {
	t.Helper()
	p := filepath.Join(e.Home, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func second(id string) Input {
	in := base(id)
	in.Text, in.About = "커밋 메시지는 한국어로 쓴다.", []string{"커밋 메시지"}
	return in
}

// 담긴 지우기가 review/ 에 남아 있어도 다음 등록의 커밋이 막히지 않는다.
func TestCommitNotJammedByStagedDeletion(t *testing.T) {
	e := newEnv(t)
	git := repoHome(t, e)
	put(t, e, "review/a--b.json", "{\"n\":1}\n")
	put(t, e, "review/c--d.json", "{\"n\":2}\n")
	git("add", "-A", "--", "review")
	git("commit", "-q", "-m", "준비")
	git("rm", "-q", "--", "review/a--b.json", "review/c--d.json")

	mustAdd(t, e, base("one"), "added")

	if st := git("status", "--porcelain", "--", "items", "review"); st != "" {
		t.Errorf("남은 변경: %q", st)
	}
	if log := read(e, "ledger/errors.log"); log != "" {
		t.Errorf("오류 기록: %q", log)
	}
}

// 커밋이 실패해 담긴 채 남은 변경은 다음 호출이 따로 커밋한다.
func TestCommitLeftoverAfterFailure(t *testing.T) {
	e := newEnv(t)
	git := repoHome(t, e)
	put(t, e, ".git/hooks/pre-commit", "#!/bin/sh\necho '시험 훅이 막음' >&2\nexit 1\n")
	mustAdd(t, e, base("one"), "added")
	if st := git("status", "--porcelain", "--", "items"); st != "A  items/one.md" {
		t.Fatalf("담긴 채 남아야 함: %q", st)
	}
	if log := read(e, "ledger/errors.log"); !strings.Contains(log, "git commit 실패: exit status 1: 시험 훅이 막음") {
		t.Errorf("오류 기록: %q", log)
	}
	if err := os.Remove(filepath.Join(e.Home, ".git/hooks/pre-commit")); err != nil {
		t.Fatal(err)
	}

	mustAdd(t, e, second("two"), "added")

	if log := git("log", "--format=%s"); log != "add: two\n"+leftoverMsg {
		t.Errorf("커밋 = %q", log)
	}
	if files := git("show", "--name-only", "--format=", "HEAD~1"); files != "items/one.md" {
		t.Errorf("남은 것의 커밋 = %q", files)
	}
	if files := git("show", "--name-only", "--format=", "HEAD"); files != "items/two.md" {
		t.Errorf("이번 커밋 = %q", files)
	}
}

// 담은 뒤 손으로 또 고친 항목은 남은 것 커밋에 섞지 않는다.
func TestCommitLeftoverSkipsFurtherEdits(t *testing.T) {
	e := newEnv(t)
	git := repoHome(t, e)
	mustAdd(t, e, base("one"), "added")
	put(t, e, "items/one.md", read(e, "items/one.md")+"담은 줄.\n")
	git("add", "--", "items/one.md")
	put(t, e, "items/one.md", read(e, "items/one.md")+"담지 않은 줄.\n")

	mustAdd(t, e, second("two"), "added")

	if st := git("status", "--porcelain", "--", "items"); st != "MM items/one.md" {
		t.Errorf("그대로 남아야 함: %q", st)
	}
	if log := read(e, "ledger/errors.log"); log != "" {
		t.Errorf("오류 기록: %q", log)
	}
}

// review 에 담아 둔 새 파일을 지운 뒤에도(AD) 커밋이 막히지 않는다.
func TestCommitAddedThenDeletedReview(t *testing.T) {
	e := newEnv(t)
	git := repoHome(t, e)
	put(t, e, "review/a--b.json", "{}\n")
	git("add", "--", "review")
	if err := os.Remove(filepath.Join(e.Home, "review/a--b.json")); err != nil {
		t.Fatal(err)
	}

	mustAdd(t, e, base("one"), "added")

	if st := git("status", "--porcelain", "--", "items", "review"); st != "" {
		t.Errorf("남은 변경: %q", st)
	}
	if log := read(e, "ledger/errors.log"); log != "" {
		t.Errorf("오류 기록: %q", log)
	}
}

// index.lock 이 잠깐 있다가 사라지면 다시 해서 성공한다.
func TestCommitRetriesOnIndexLock(t *testing.T) {
	e := newEnv(t)
	git := repoHome(t, e)
	lock := filepath.Join(e.Home, ".git/index.lock")
	put(t, e, ".git/index.lock", "")
	// git add 가 적어도 한 번 잠금에 걸리도록 첫 status 가 지나갈 시간을 넉넉히 두고 지운다.
	removed := make(chan error, 1)
	go func() {
		time.Sleep(500 * time.Millisecond)
		removed <- os.Remove(lock)
	}()
	start := time.Now()
	commitAfterWrite(t, e)
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 500*time.Millisecond {
		t.Error("잠금이 풀리기 전에 끝남")
	}
	if msg := git("log", "-1", "--format=%s"); msg != "add: one" {
		t.Errorf("커밋 = %q", msg)
	}
	if log := read(e, "ledger/errors.log"); log != "" {
		t.Errorf("오류 기록: %q", log)
	}
}

// commitAfterWrite 는 색인 만들기 같은 앞 단계의 시간에 기대지 않고 커밋만 부른다.
func commitAfterWrite(t *testing.T, e Env) {
	t.Helper()
	put(t, e, "items/one.md", "내용\n")
	commitHome(e, "add", "add: one", []string{"one"})
}

// git 이 실패하면 오류 기록에 표준 오류의 글이 들어간다. 잠금이 풀리지 않으면 정해진 횟수만 다시 한다.
func TestCommitLogsStderr(t *testing.T) {
	e := newEnv(t)
	repoHome(t, e)
	put(t, e, ".git/index.lock", "")
	commitAfterWrite(t, e)
	log := read(e, "ledger/errors.log")
	if !strings.Contains(log, "git add 실패: exit status 128: fatal: ") || !strings.Contains(log, "index.lock") || strings.Count(log, "\n") != 1 {
		t.Errorf("오류 기록: %q", log)
	}
}

// 이름 바꾸기는 새 경로와 원래 경로를 함께 돌려주고, 담긴 이름 바꾸기도 커밋된다.
func TestChangedPathsRename(t *testing.T) {
	got := changedPaths([]byte("R  review/new.json\x00review/old.json\x00?? items/a.md\x00"))
	want := []change{{"review/new.json", 'R', ' '}, {"review/old.json", 'D', ' '}, {"items/a.md", '?', '?'}}
	if !slices.Equal(got, want) {
		t.Errorf("경로 = %+v", got)
	}

	e := newEnv(t)
	git := repoHome(t, e)
	put(t, e, "review/old.json", "{\"n\":1}\n")
	git("add", "--", "review")
	git("commit", "-q", "-m", "준비")
	git("mv", "review/old.json", "review/new.json")
	commitHome(e, "review", "review: 이름", nil)
	if st := git("status", "--porcelain", "--", "review"); st != "" {
		t.Errorf("남은 변경: %q", st)
	}
	if log := read(e, "ledger/errors.log"); log != "" {
		t.Errorf("오류 기록: %q", log)
	}
}

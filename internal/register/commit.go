package register

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/hee-develop/heka/internal/ledger"
)

const (
	// commitTimeout 은 자동 커밋 한 번에 부르는 git 명령 전체의 상한이다.
	commitTimeout = 15 * time.Second
	// lockRetries 는 index.lock 충돌 때 다시 하는 횟수다.
	lockRetries = 3
	// lockWait 는 처음 다시 하기 전에 쉬는 시간이다. 다시 할 때마다 두 배가 된다.
	lockWait = 200 * time.Millisecond
	// leftoverMsg 는 앞선 호출이 담아 두고 커밋하지 못한 변경을 커밋할 때 쓰는 글이다.
	leftoverMsg = "앞선 자동 커밋이 실패해 남은 변경"
	// stderrLimit 은 오류 기록에 남기는 git 표준 오류 첫 줄의 글자 수 상한이다.
	stderrLimit = 200
)

// change 는 git status --porcelain 이 알려 준 경로 하나다. x 는 색인 쪽, y 는 작업 폴더 쪽 상태다.
type change struct {
	path string
	x, y byte
}

type committer struct {
	ctx   context.Context
	e     Env
	event string
}

// commitHome 은 앞선 실패로 담긴 채 남은 변경을 먼저 따로 커밋하고, 이번 호출이 다룬 ids 의 항목 파일과 review 의 변경을 msg 로 커밋한다.
// 실패는 오류 기록에만 남긴다.
func commitHome(e Env, event, msg string, ids []string) {
	ctx, cancel := context.WithTimeout(context.Background(), commitTimeout)
	defer cancel()
	c := committer{ctx, e, event}
	c.commitLeftover()

	// 이 호출이 다룬 항목의 파일(items/<id>.md)과 검토 목록(review/)에서 바뀐 것만 커밋한다.
	// 손으로 고쳐 두고 아직 커밋하지 않은 다른 항목 파일이 엉뚱한 메시지의 커밋에 섞이지 않게 하려는 것이다.
	// review 는 heka 만 쓰는 폴더라 통째로 본다. 없는 경로는 git status 가 무시한다.
	cand := []string{"review"}
	for _, id := range ids {
		cand = append(cand, "items/"+id+".md")
	}
	changes, ok := c.status(cand)
	if !ok || len(changes) == 0 {
		return
	}
	var all, unstaged []string
	for _, ch := range changes {
		all = append(all, ch.path)
		// 이미 다 담긴 경로를 git add 에 넘기면 담긴 지우기는 맞는 파일이 없다며 실패한다.
		if ch.y != ' ' {
			unstaged = append(unstaged, ch.path)
		}
	}
	if len(unstaged) > 0 && !c.write(append([]string{"add", "-A", "--"}, unstaged...)...) {
		return
	}
	c.commit(msg, all)
}

// commitLeftover 는 items/ 와 review/ 에서 색인에만 바뀐 것이 있는 경로를 고정 글로 커밋한다.
// 담은 뒤 작업 폴더에서 또 바뀐 경로는 둔다. 경로를 주는 git commit 은 작업 폴더의 내용을 담으므로 손으로 고친 것이 섞인다.
func (c committer) commitLeftover() {
	changes, ok := c.status([]string{"items", "review"})
	if !ok {
		return
	}
	untracked := map[string]bool{}
	for _, ch := range changes {
		if ch.x == '?' {
			untracked[ch.path] = true
		}
	}
	var paths []string
	for _, ch := range changes {
		if ch.x != ' ' && ch.x != '?' && ch.y == ' ' && !untracked[ch.path] {
			paths = append(paths, ch.path)
		}
	}
	if len(paths) > 0 {
		c.commit(leftoverMsg, paths)
	}
}

func (c committer) status(paths []string) ([]change, bool) {
	out, err := c.git(append([]string{"status", "--porcelain", "-z", "--untracked-files=all", "--"}, paths...)...)
	if err != nil {
		c.logFailure("status", err)
		return nil, false
	}
	return changedPaths(out), true
}

// commit 은 paths 가운데 실제로 담긴 변경이 있는 경로만 커밋한다.
// 담은 뒤 지운 새 파일처럼 HEAD 에도 색인에도 없는 경로를 넘기면 git commit 이 실패하기 때문이다.
func (c committer) commit(msg string, paths []string) {
	staged := func() ([]string, error) {
		out, err := c.git(append([]string{"diff", "--cached", "--name-only", "--no-renames", "-z", "--"}, paths...)...)
		return strings.FieldsFunc(string(out), func(r rune) bool { return r == 0 }), err
	}
	names, err := staged()
	if err != nil {
		c.logFailure("diff", err)
		return
	}
	if len(names) == 0 {
		return
	}
	err = c.retryLocked(append([]string{"commit", "-m", msg, "--"}, names...))
	if err == nil {
		return
	}
	// 그 사이 다른 프로세스가 같은 변경을 커밋했으면 실패가 아니다.
	if left, lerr := staged(); lerr == nil && len(left) == 0 {
		return
	}
	c.logFailure("commit", err)
}

// write 는 색인을 고치는 git 명령을 부르고, 실패하면 오류 기록에 남긴다.
func (c committer) write(args ...string) bool {
	if err := c.retryLocked(args); err != nil {
		c.logFailure(args[0], err)
		return false
	}
	return true
}

// retryLocked 는 index.lock 때문에 실패한 명령을 잠깐 쉬었다가 다시 한다. 다른 이유의 실패는 다시 하지 않는다.
func (c committer) retryLocked(args []string) error {
	wait := lockWait
	for i := 0; ; i++ {
		_, err := c.git(args...)
		if err == nil || i == lockRetries || !strings.Contains(stderrOf(err), "index.lock") {
			return err
		}
		select {
		case <-c.ctx.Done():
			return err
		case <-time.After(wait):
		}
		wait *= 2
	}
}

func (c committer) git(args ...string) ([]byte, error) {
	return exec.CommandContext(c.ctx, "git", append([]string{"-C", c.e.Home}, args...)...).Output()
}

func (c committer) logFailure(sub string, err error) {
	msg := "git " + sub + " 실패: " + err.Error()
	if line, _, _ := strings.Cut(strings.TrimSpace(stderrOf(err)), "\n"); line != "" {
		if r := []rune(line); len(r) > stderrLimit {
			line = string(r[:stderrLimit])
		}
		msg += ": " + line
	}
	ledger.LogError(c.e.Home, c.event, msg, c.e.Now)
}

func stderrOf(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(exit.Stderr)
	}
	return ""
}

// changedPaths 는 git status --porcelain -z 출력에서 바뀐 경로를 뽑는다.
// 이름 바꾸기 줄 뒤에 붙는 원래 경로는 지워진 경로로 함께 돌려주고, 복사 줄의 원래 경로는 바뀐 것이 아니므로 건너뛴다.
func changedPaths(out []byte) []change {
	var changes []change
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 4 {
			continue
		}
		x, y := f[0], f[1]
		changes = append(changes, change{f[3:], x, y})
		renamed := x == 'R' || y == 'R'
		if !renamed && x != 'C' && y != 'C' {
			continue
		}
		i++
		if !renamed || i >= len(fields) {
			continue
		}
		old := change{fields[i], 'D', ' '} // 담긴 이름 바꾸기
		if y == 'R' {                      // 작업 폴더에서만 바꾼 이름
			old.x, old.y = ' ', 'D'
		}
		changes = append(changes, old)
	}
	return changes
}

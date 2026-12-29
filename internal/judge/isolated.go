package judge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// isolatedName 은 RunIsolated 가 명령을 띄우는 폴더의 이름이다.
const isolatedName = "heka-judge-cwd"

// IsIsolated 는 작업 폴더가 RunIsolated 의 것인가. 이름만 본다(임시 폴더의 경로는 심볼릭 링크로 달리 적힐 수 있다).
func IsIsolated(cwd string) bool { return filepath.Base(cwd) == isolatedName }

// IsIsolatedTranscript 는 세션 기록의 경로가 RunIsolated 의 폴더에서 연 세션의 것인가. 기록 파일이 없어도 가릴 수 있다.
// Claude Code 는 기록을 작업 폴더의 경로를 "-" 로 이은 이름의 폴더에 둔다.
func IsIsolatedTranscript(path string) bool {
	return strings.HasSuffix(filepath.Base(filepath.Dir(path)), "-"+isolatedName)
}

// RunIsolated 는 RunCommand 와 같되, 명령이 AI 도구를 띄워도 그 세션이 일한 세션으로 세이지 않게 한다.
// HEKA_SHADOW=1 을 넘겨 그 세션의 훅이 그림자로만 돌게 하고, 임시 폴더 아래의 빈 폴더에서 띄워 작업 폴더의 지침이 섞이지 않게 한다.
// 시간이 지나면 명령이 띄운 하위 프로세스까지 끝낸다.
func RunIsolated(ctx context.Context, command []string, timeout time.Duration, in string) (string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	dir := filepath.Join(os.TempDir(), isolatedName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := command[0]
	if strings.Contains(name, "/") { // 상대 경로는 옮기기 전의 폴더에서 푼다
		if abs, err := filepath.Abs(name); err == nil {
			name = abs
		}
	}
	cmd := exec.CommandContext(ctx, name, command[1:]...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HEKA_SHADOW=1")
	cmd.Stdin = strings.NewReader(in)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.WaitDelay = time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("%w: %w", errTimeout, ctx.Err())
		}
		return "", fmt.Errorf("판정 명령 실패: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

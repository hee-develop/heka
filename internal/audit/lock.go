package audit

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrRunning 은 다른 판정이 돌고 있다는 오류다.
var ErrRunning = errors.New("이미 실행 중입니다")

// Lock 은 판정이 한 번에 하나만 돌게 한다. 돌고 있으면 기다리지 않고 ErrRunning 이다.
// 세션 상태의 잠금(폴더 만들기)과 달리 파일 잠금을 쓴다. 판정은 몇 시간 걸릴 수 있어 오래된 잠금을 죽은 것으로 볼 수 없고,
// 파일 잠금은 프로세스가 어떻게 끝나든 풀린다.
func Lock(home string) (release func(), err error) {
	dir := filepath.Join(home, "audits")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".judge.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrRunning
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}

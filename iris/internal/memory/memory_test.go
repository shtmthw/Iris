package memory

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestTotal(t *testing.T) {
	files := map[string]string{"/proc/meminfo": "MemFree: 1 kB\nMemTotal:         966656 kB\n", "/proc/self/cgroup": "0::/system.slice/iris.service\n"}
	read := func(p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, os.ErrNotExist
	}
	if n := total(read); n != 966656<<10 {
		t.Fatal(n)
	}
	files["/sys/fs/cgroup/system.slice/iris.service/memory.max"] = "max\n"
	files["/sys/fs/cgroup/system.slice/memory.max"] = "734003200\n"
	if n := total(read); n != 734003200 {
		t.Fatal(n)
	}
	delete(files, "/proc/meminfo")
	if n := total(read); n != 0 {
		t.Fatal(n)
	}
}

func TestLow(t *testing.T) {
	for _, c := range []struct {
		mode  string
		total uint64
		want  bool
	}{{"auto", 944 << 20, true}, {"", 944 << 20, true}, {"auto", 4 << 30, false}, {"auto", 0, false}, {"on", 16 << 30, true}, {"off", 944 << 20, false}} {
		if Low(c.mode, c.total) != c.want {
			t.Error(c)
		}
	}
	if n := GoLimit(944 << 20); n != 236<<20 {
		t.Fatal(n)
	}
}

func TestGate(t *testing.T) {
	g := NewGate()
	leave, err := g.Enter(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := g.Enter(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	leave()
	if leave, err = g.Enter(context.Background()); err != nil {
		t.Fatal(err)
	}
	leave()
	var none *Gate
	if leave, err := none.Enter(context.Background()); err != nil || leave == nil {
		t.Fatal("a nil gate must be open")
	}
}

package cache

import (
	"crypto/sha256"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMaintenanceProgressUnderContention(t *testing.T) {
	dir := fixtureRoot(t)
	const maxPlain = 15 << 20
	paths := []string{filepath.Join(dir, "maximum"), filepath.Join(dir, "next")}
	var buf [32 << 10]byte
	for i, size := range []int{maxPlain, 2 << 20} {
		f, err := os.Create(paths[i])
		if err != nil {
			t.Fatal(err)
		}
		for range size / len(buf) {
			if _, err := f.Write(buf[:]); err != nil {
				f.Close()
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var active, due bool
	var attempts, rejected atomic.Int64
	tryRequest := func() {
		mu.Lock()
		defer mu.Unlock()
		attempts.Add(1)
		if active || due {
			rejected.Add(1)
		}
	}
	stop := make(chan struct{})
	seens := make(chan int, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			tryRequest()
			seens <- i
			for {
				select {
				case <-stop:
					return
				default:
					tryRequest()
					runtime.Gosched()
				}
			}
		})
	}
	defer func() { close(stop); wg.Wait() }()
	cursor := 0
	for batch, want := range []int64{maxPlain, 2 << 20} {
		mu.Lock()
		due = true
		mu.Unlock()
		if batch == 0 {
			for range 8 {
				<-seens
			}
		}
		tryRequest()
		mu.Lock()
		active = true
		mu.Unlock()
		start := time.Now()
		var consumed int64
		for _, path := range paths[cursor:] {
			if time.Since(start) >= 2*time.Second {
				break
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st, err := f.Stat()
			if err != nil {
				f.Close()
				t.Fatal(err)
			}
			if st.Size() > maxFile-consumed {
				f.Close()
				break
			}
			n, err := io.CopyBuffer(sha256.New(), io.LimitReader(f, st.Size()), buf[:])
			f.Close()
			if err != nil || n != st.Size() {
				t.Fatalf("batch read %d: %v", n, err)
			}
			consumed += n
			cursor++
		}
		mu.Lock()
		active, due = false, false
		mu.Unlock()
		if consumed != want || cursor != batch+1 || time.Since(start) >= 2*time.Second {
			t.Fatalf("batch %d cursor=%d consumed=%d elapsed=%s", batch, cursor, consumed, time.Since(start))
		}
		t.Logf("batch %d advanced cursor to %d with %d actual bytes", batch+1, cursor, consumed)
	}
	if rejected.Load() < 10 {
		t.Fatalf("insufficient contention: %d refusals", rejected.Load())
	}
	t.Logf("8 contenders; attempts=%d busy=%d", attempts.Load(), rejected.Load())
}

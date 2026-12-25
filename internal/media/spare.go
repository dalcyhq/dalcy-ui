package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// A second background render starts only while half of the processor time is free, since the first one takes about a
// third of a 16-thread machine, and while spareMemoryStart is available. It stops when other work leaves less than a
// quarter: even at the lowest priority it slows the first render on a machine that is full. It also stops when less
// than spareMemoryKeep is available.
const (
	spareStart       = 2 // the parts of the processor time of which one must be free
	spareKeep        = 4
	spareCores       = 4 // with fewer processors one render at a time is all the machine gets
	spareMemoryStart = 4 << 30
	spareMemoryKeep  = 2 << 30
	spareSample      = 200 * time.Millisecond // the shortest time a processor sample covers
	spareSampleMax   = 2 * time.Second        // a longer or older sample says nothing about now
)

// machine tells whether the computer has processors and memory to spare. It reads Linux's /proc, and says no when it
// cannot.
type machine struct {
	proc  string // the /proc folder
	cores int    // the processors dalcy-ui may use

	mu   sync.Mutex
	last cpuTimes // the counters as read at at
	at   time.Time
	past cpuTimes // what they grew by since the reading before, or zero when that one was too old
}

func newMachine() *machine { return &machine{proc: "/proc", cores: runtime.GOMAXPROCS(0)} }

// SetMachine makes the app read the processors and memory from another /proc folder, as a test with a browser does to
// make sure that the section ahead renders. It is called before the app's first session.
func (a *App) SetMachine(proc string, cores int) { a.machine = &machine{proc: proc, cores: cores} }

// cpuTimes are the ticks all processors spent since boot. nice are those of low-priority processes, which the second
// render is, so they are free to any other work.
type cpuTimes struct{ idle, nice, total int64 }

// room reports whether at least one part in parts of the last sample's processor time was idle or low-priority, and mem
// bytes are available. m.mu is held.
func (m *machine) room(parts int64, mem uint64) bool {
	available, err := m.memory()
	return err == nil && available >= mem && m.past.total > 0 && parts*(m.past.idle+m.past.nice) >= m.past.total
}

// canStart reports whether a second render may start now. It waits for a processor sample when it has no recent one.
func (m *machine) canStart(ctx context.Context) bool {
	if m.cores < spareCores {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.sample() {
		return false
	}
	if m.past.total == 0 {
		select {
		case <-time.After(spareSample):
		case <-ctx.Done():
			return false
		}
		if !m.sample() {
			return false
		}
	}
	return m.room(spareStart, spareMemoryStart)
}

// mayStay reports whether a running second render may go on.
func (m *machine) mayStay() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sample() && m.room(spareKeep, spareMemoryKeep)
}

// sample reads the processor times, unless the last sample is newer than spareSample. m.mu is held.
func (m *machine) sample() bool {
	age := time.Since(m.at)
	if age < spareSample {
		return true
	}
	b, err := os.ReadFile(filepath.Join(m.proc, "stat"))
	if err != nil {
		return false
	}
	var user, nice, system, idle, iowait, irq, softirq, steal int64
	if _, err := fmt.Sscanf(string(b), "cpu %d %d %d %d %d %d %d %d", &user, &nice, &system, &idle, &iowait, &irq,
		&softirq, &steal); err != nil {
		return false
	}
	now := cpuTimes{idle: idle + iowait, nice: nice, total: user + nice + system + idle + iowait + irq + softirq + steal}
	m.past = cpuTimes{}
	if age <= spareSampleMax {
		m.past = cpuTimes{idle: now.idle - m.last.idle, nice: now.nice - m.last.nice, total: now.total - m.last.total}
	}
	m.last, m.at = now, time.Now()
	return true
}

// memory is the bytes a new process can use without swapping.
func (m *machine) memory() (uint64, error) {
	b, err := os.ReadFile(filepath.Join(m.proc, "meminfo"))
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(string(b)) {
		var kb uint64
		if _, err := fmt.Sscanf(line, "MemAvailable: %d kB", &kb); err == nil {
			return kb << 10, nil
		}
	}
	return 0, errors.New("the kernel does not say how much memory is available")
}

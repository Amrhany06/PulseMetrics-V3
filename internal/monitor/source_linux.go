//go:build linux

// Linux adapter: /proc/stat and /proc/meminfo. Used for development and CI;
// the demonstration platform is Windows.
package monitor

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// linuxSource implements source.
type linuxSource struct{}

// newSource checks that /proc is readable.
func newSource() (source, error) {
	// CHECK — Confirm that the kernel statistics file is available.
	if _, err := os.Stat("/proc/stat"); err != nil {
		return nil, err
	}
	return linuxSource{}, nil
}

func (linuxSource) name() string { return "linux" }

// cpu parses the aggregate "cpu" line of /proc/stat:
//
//	cpu  user nice system idle iowait irq softirq steal guest guest_nice
//
// Values are clock ticks. idle + iowait count as idle. guest time is
// already included in user/nice, so only the first eight fields are summed.
func (linuxSource) cpu() (cpuTimes, error) {
	// CPU — Read cumulative counters for the host from procfs.
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTimes{}, err
	}
	// CLEANUP — Close f even when a later operation returns an error.
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		// HOST — Select the aggregate cpu row and skip individual cores.
		if len(fields) < 9 || fields[0] != "cpu" {
			continue
		}
		var v [8]uint64
		for i := range v {
			// PARSE — Convert the first eight counters from decimal text.
			if v[i], err = strconv.ParseUint(fields[i+1], 10, 64); err != nil {
				return cpuTimes{}, fmt.Errorf("parse /proc/stat: %w", err)
			}
		}
		var total uint64
		for _, x := range v {
			total += x
		}
		// IDLE — This adapter includes I/O wait in the idle count.
		return cpuTimes{idle: v[3] + v[4], total: total}, nil
	}
	return cpuTimes{}, errors.New("no cpu line in /proc/stat")
}

// memory reads MemTotal and MemAvailable (kB) from /proc/meminfo.
func (linuxSource) memory() (memInfo, error) {
	// RAM — Read the kernel's estimate of available physical memory.
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return memInfo{}, err
	}
	// CLEANUP — Close f even when a later operation returns an error.
	defer f.Close()
	var m memInfo
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		// UNITS — Convert the two selected KiB fields to bytes.
		switch fields[0] {
		case "MemTotal:":
			m.total = kb * 1024
		case "MemAvailable:":
			m.available = kb * 1024
		}
	}
	// CHECK — A missing total prevents a meaningful percentage.
	if m.total == 0 {
		return memInfo{}, errors.New("MemTotal missing from /proc/meminfo")
	}
	return m, nil
}

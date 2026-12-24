package main

import (
	"testing"

	"github.com/opencontainers/runtime-spec/specs-go"
)

func TestSeccompAllowsPtyAndTee(t *testing.T) {
	names := map[string]bool{}
	ioctls := map[uint64]bool{}
	for _, s := range ciSeccompProfile(false).Syscalls {
		if s.Action != specs.ActAllow {
			continue
		}
		for _, n := range s.Names {
			if n == "ioctl" {
				if len(s.Args) != 1 {
					t.Fatal("ioctl allowed without a command filter")
				}
				ioctls[s.Args[0].Value] = true
			}
			names[n] = true
		}
	}
	for _, n := range []string{"tee", "sched_getparam", "sched_getscheduler"} {
		if !names[n] {
			t.Errorf("%s is not allowed", n)
		}
	}
	for _, c := range []uint64{0x5401, 0x5402, 0x802C542A, 0x402C542B, 0x540B, 0x540C, 0x540D, 0x80045430, 0x40045431, 0x5441} {
		if !ioctls[c] {
			t.Errorf("ioctl %#x is not allowed", c)
		}
	}
	// TIOCSTI and TIOCSETD.
	for _, c := range []uint64{0x5412, 0x5423} {
		if ioctls[c] {
			t.Errorf("ioctl %#x must stay blocked", c)
		}
	}
}

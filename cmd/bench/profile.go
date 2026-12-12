package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"runtime/trace"
	"strings"
)

// startProfile starts the profile of -profile. stop writes the rest of it.
func startProfile(spec string) (stop func(), err error) {
	kind, name, ok := strings.Cut(spec, "=")
	if !ok || name == "" {
		return nil, errors.New("-profile: must look like cpu=file")
	}
	f, err := os.Create(name)
	if err != nil {
		return nil, err
	}
	end := func() {}
	switch kind {
	case "cpu":
		err, end = pprof.StartCPUProfile(f), pprof.StopCPUProfile
	case "trace":
		err, end = trace.Start(f), trace.Stop
	case "mutex":
		runtime.SetMutexProfileFraction(10)
	case "block":
		runtime.SetBlockProfileRate(1000) // one event per microsecond of waiting
	case "allocs":
		runtime.MemProfileRate = 4 << 10
	default:
		err = fmt.Errorf("-profile: unknown kind %q", kind)
	}
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return func() {
		end()
		if p := pprof.Lookup(kind); p != nil {
			err = p.WriteTo(f, 0)
		}
		if err = errors.Join(err, f.Close()); err != nil {
			fmt.Fprintln(os.Stderr, "bench: profile:", err)
		}
	}, nil
}

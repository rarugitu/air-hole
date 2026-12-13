package main

import (
	"bytes"
	"io"
	"log"
	"net"
	"strings"
	"testing"
)

func TestParseFlags(t *testing.T) {
	var out, errb bytes.Buffer
	opts, code, done := parseFlags([]string{"-o", "/tmp/x", "-n", "Mine", "--paper", "letter", "-i", "en0", "-i", "en1"}, &out, &errb)
	if done || code != 0 {
		t.Fatalf("done=%v code=%d err=%s", done, code, errb.String())
	}
	if opts.output != "/tmp/x" || opts.name != "Mine" || opts.paper != "letter" || len(opts.interfaces) != 2 || opts.portSet {
		t.Errorf("opts = %+v", opts)
	}
	opts, _, _ = parseFlags([]string{"-p", "9000"}, &out, &errb)
	if opts.port != 9000 || !opts.portSet {
		t.Errorf("--port: %+v", opts)
	}
	for _, args := range [][]string{{"--bogus"}, {"extra-arg"}, {"--port", "70000"}} {
		if _, code, done := parseFlags(args, io.Discard, io.Discard); !done || code != 2 {
			t.Errorf("%v: done=%v code=%d, want usage error", args, done, code)
		}
	}
	out.Reset()
	if _, code, done := parseFlags([]string{"--help"}, &out, io.Discard); !done || code != 0 || !strings.Contains(out.String(), "--output") {
		t.Errorf("--help: code=%d out=%s", code, out.String())
	}
	out.Reset()
	if _, code, done := parseFlags([]string{"--version"}, &out, io.Discard); !done || code != 0 || !strings.HasPrefix(out.String(), "air-hole ") {
		t.Errorf("--version: %s", out.String())
	}
}

func TestListenPortFallback(t *testing.T) {
	busy, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	port := busy.Addr().(*net.TCPAddr).Port
	errlog := log.New(io.Discard, "", 0)

	ls, got, err := listen(options{port: port}, errlog)
	if err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if got == port || got == 0 {
		t.Errorf("fallback port = %d", got)
	}
	for _, l := range ls {
		l.Close()
	}
	if _, _, err := listen(options{port: port, portSet: true}, errlog); err == nil {
		t.Error("explicit busy --port must fail")
	}
}

func TestRunBadOptions(t *testing.T) {
	if code := run([]string{"--paper", "a3", "--mdns", "none", "-o", t.TempDir()}, io.Discard, io.Discard); code != 2 {
		t.Errorf("bad --paper: code %d", code)
	}
	if code := run([]string{"--mdns", "bogus", "-o", t.TempDir()}, io.Discard, io.Discard); code != 1 {
		t.Errorf("bad --mdns: code %d", code)
	}
}

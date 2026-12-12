package claudesession

import (
	"os"
	"path/filepath"
	"strconv"
)

// SelfAddress is the peer address of this process, of the form
// uds:<socket path>, and empty when this process publishes no record. A
// message that names it as its sender carries a reply address, so the
// recipient answers with one call instead of searching a listing.
func SelfAddress() string {
	dir, err := SessionsDir()
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(os.Getpid())+".json"))
	if err != nil {
		return ""
	}
	rec, err := decodeRecord(raw)
	if err != nil || rec.Socket == "" {
		return ""
	}
	return "uds:" + rec.Socket
}

// SelfToken is the peer token of the Claude Code session that started this
// process, and empty outside one. A message carrying it authenticates as
// that session's own hook or command.
func SelfToken() string { return os.Getenv(SelfTokenEnv) }

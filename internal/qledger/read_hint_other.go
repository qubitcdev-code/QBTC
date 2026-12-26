//go:build !linux

package qledger

func hintJournalRead([]byte, bool) {}

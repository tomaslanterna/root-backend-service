package main

import "testing"

func TestSafelyRecoversPanics(t *testing.T) {
	ran := false
	safely("test worker", func() { panic("boom") })
	safely("test worker", func() { ran = true })
	if !ran {
		t.Fatal("worker did not keep running after a panic")
	}
}

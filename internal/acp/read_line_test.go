package acp

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadACPLineHandlesShortLongCRLFAndLimit(t *testing.T) {
	longPayload := strings.Repeat("a", 24*1024)
	input := "short\r\n" + longPayload + "\ntrailing-no-nl"
	br := bufio.NewReaderSize(strings.NewReader(input), 8192)

	got1, err := readACPLine(br)
	if err != nil || string(got1) != "short" {
		t.Fatalf("line 1 = (%q, %v), want (%q, nil)", got1, err, "short")
	}
	got2, err := readACPLine(br)
	if err != nil || string(got2) != longPayload {
		t.Fatalf("line 2 len=%d err=%v, want len=%d err=nil", len(got2), err, len(longPayload))
	}
	got3, err := readACPLine(br)
	if err != nil || string(got3) != "trailing-no-nl" {
		t.Fatalf("line 3 = (%q, %v), want (%q, nil)", got3, err, "trailing-no-nl")
	}
	if _, err := readACPLine(br); !errors.Is(err, io.EOF) {
		t.Fatalf("after EOF err = %v, want io.EOF", err)
	}

	// Exact maxACPFrameBytes with trailing \n succeeds.
	exact := bytes.Repeat([]byte{'x'}, maxACPFrameBytes)
	exact = append(exact, '\n')
	gotExact, err := readACPLine(bufio.NewReaderSize(bytes.NewReader(exact), 8192))
	if err != nil || len(gotExact) != maxACPFrameBytes {
		t.Fatalf("exact limit = (len=%d, %v), want (len=%d, nil)", len(gotExact), err, maxACPFrameBytes)
	}

	// Exceeding maxACPFrameBytes returns bufio.ErrTooLong.
	tooBig := bytes.Repeat([]byte{'y'}, maxACPFrameBytes+1)
	tooBig = append(tooBig, '\n')
	if _, err := readACPLine(bufio.NewReaderSize(bytes.NewReader(tooBig), 8192)); !errors.Is(err, bufio.ErrTooLong) {
		t.Fatalf("over limit err = %v, want bufio.ErrTooLong", err)
	}
}

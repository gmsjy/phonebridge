package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestWAVWriterFinalizesHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.wav")
	w, err := NewWAVWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Write(make([]byte, micFrameBytes)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		t.Fatalf("invalid RIFF header: %q", data[:12])
	}
	if got := binary.LittleEndian.Uint32(data[40:44]); got != micFrameBytes {
		t.Fatalf("data size = %d, want %d", got, micFrameBytes)
	}
	if len(data) != 44+micFrameBytes {
		t.Fatalf("file size = %d, want %d", len(data), 44+micFrameBytes)
	}
}

func TestWAVWriterFinalizesHeaderAfterManyWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "long.wav")
	w, err := NewWAVWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	const frames = 120
	frame := make([]byte, micFrameBytes)
	for i := 0; i < frames; i++ {
		if err := w.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes := uint32(frames * micFrameBytes)
	if got := binary.LittleEndian.Uint32(data[40:44]); got != wantBytes {
		t.Fatalf("data size = %d, want %d", got, wantBytes)
	}
	if len(data) != 44+int(wantBytes) {
		t.Fatalf("file size = %d, want %d", len(data), 44+wantBytes)
	}
}

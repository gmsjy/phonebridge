package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"time"
)

const wavHeaderRefreshInterval = time.Second

// WAVWriter appends mono 48 kHz 16-bit PCM and fills in the RIFF sizes on close.
type WAVWriter struct {
	file            *os.File
	path            string
	dataBytes       uint32
	headerWrittenAt time.Time
	closed          bool
}

// NewWAVWriter creates an empty mono 48 kHz / 16-bit WAV file.
func NewWAVWriter(path string) (*WAVWriter, error) {
	file, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	w := &WAVWriter{file: file, path: path}
	if err := w.writeHeader(); err != nil {
		file.Close()
		os.Remove(path)
		return nil, err
	}
	if _, err := file.Seek(44, io.SeekStart); err != nil {
		file.Close()
		os.Remove(path)
		return nil, err
	}
	w.headerWrittenAt = time.Now()
	return w, nil
}

// Path returns the underlying file path.
func (w *WAVWriter) Path() string {
	return w.path
}

// Write appends raw 16-bit PCM bytes.
func (w *WAVWriter) Write(pcm []byte) error {
	if w.closed {
		return fmt.Errorf("wav writer is closed")
	}
	if len(pcm)%2 != 0 {
		return fmt.Errorf("pcm length must be even")
	}
	n, err := w.file.Write(pcm)
	w.dataBytes += uint32(n)
	if err == nil && time.Since(w.headerWrittenAt) >= wavHeaderRefreshInterval {
		err = w.writeHeader()
		if err == nil {
			w.headerWrittenAt = time.Now()
		}
	}
	return err
}

// Close finalizes the RIFF header and closes the file.
func (w *WAVWriter) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true

	writeErr := w.writeHeader()
	closeErr := w.file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func (w *WAVWriter) writeHeader() error {
	var header [44]byte
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], 36+w.dataBytes)
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], micChannels)
	binary.LittleEndian.PutUint32(header[24:28], sampleRate)
	binary.LittleEndian.PutUint32(header[28:32], sampleRate*micChannels*2)
	binary.LittleEndian.PutUint16(header[32:34], micChannels*2)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], w.dataBytes)
	_, err := w.file.WriteAt(header[:], 0)
	return err
}

// Package buffer tests verify the thread-safe output buffer implementations.
//
// These tests cover:
//   - Basic write and read operations
//   - Multiple concurrent readers
//   - Binary data handling
//   - Context cancellation
//   - Buffer closure semantics
//   - Race conditions (run with -race flag)
package buffer

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"
	"time"
)

// TestOutputBuffer_WriteRead verifies basic write and read operations.
// It ensures data written to the buffer can be read back correctly.
func TestOutputBuffer_WriteRead(t *testing.T) {
	buf := NewOutputBuffer()
	defer buf.Close()

	// Write some data
	data := []byte("hello world")
	n, err := buf.Write(data)
	if err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	if n != len(data) {
		t.Fatalf("Write returned %d, expected %d", n, len(data))
	}

	// Create a reader
	reader := buf.Reader()

	// Read the data
	result := make([]byte, len(data))
	n, err = reader.Read(result)
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if n != len(data) {
		t.Fatalf("Read returned %d, expected %d", n, len(data))
	}
	if !bytes.Equal(result, data) {
		t.Fatalf("Read data mismatch: got %q, expected %q", result, data)
	}
}

// TestOutputBuffer_MultipleReaders verifies that multiple readers can
// independently read from the same buffer, each starting from the beginning.
// This is critical for supporting multiple gRPC clients streaming job output.
func TestOutputBuffer_MultipleReaders(t *testing.T) {
	buf := NewOutputBuffer()
	defer buf.Close()

	data := []byte("test data for multiple readers")
	buf.Write(data)

	// Create multiple readers - each should start at position 0
	numReaders := 5
	readers := make([]*BufferReader, numReaders)
	for i := 0; i < numReaders; i++ {
		readers[i] = buf.Reader()
	}

	// Each reader should get all the data from the beginning independently
	for i, reader := range readers {
		result := make([]byte, len(data))
		n, err := reader.Read(result)
		if err != nil {
			t.Fatalf("Reader %d Read failed: %v", i, err)
		}
		if n != len(data) {
			t.Fatalf("Reader %d Read returned %d, expected %d", i, n, len(data))
		}
		if !bytes.Equal(result, data) {
			t.Fatalf("Reader %d data mismatch", i)
		}
	}
}

// TestOutputBuffer_ConcurrentWriteRead tests concurrent writes and reads.
// This simulates the real-world scenario where a job produces output
// while clients are streaming it. Run with -race to detect data races.
func TestOutputBuffer_ConcurrentWriteRead(t *testing.T) {
	buf := NewOutputBuffer()

	numWrites := 100
	chunkSize := 100
	totalSize := numWrites * chunkSize

	// Create a reader before writes start - it should get all data
	reader := buf.Reader()

	var wg sync.WaitGroup
	wg.Add(2)

	// Writer goroutine - simulates job producing output
	go func() {
		defer wg.Done()
		for i := 0; i < numWrites; i++ {
			data := bytes.Repeat([]byte{byte(i)}, chunkSize)
			buf.Write(data)
			time.Sleep(time.Millisecond) // Simulate realistic timing
		}
		buf.Close() // Signal EOF to readers
	}()

	// Reader goroutine - simulates client streaming output
	var readData []byte
	go func() {
		defer wg.Done()
		for {
			chunk := make([]byte, chunkSize*10)
			n, err := reader.Read(chunk)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("Read error: %v", err)
				break
			}
			readData = append(readData, chunk[:n]...)
		}
	}()

	wg.Wait()

	// Verify all data was received
	if len(readData) != totalSize {
		t.Fatalf("Total read size %d, expected %d", len(readData), totalSize)
	}
}

// TestOutputBuffer_ReadAfterClose verifies that readers can still consume
// all data written before the buffer was closed.
// After all data is read, subsequent reads should return io.EOF.
func TestOutputBuffer_ReadAfterClose(t *testing.T) {
	buf := NewOutputBuffer()

	data := []byte("data before close")
	buf.Write(data)
	buf.Close() // Close before creating reader

	reader := buf.Reader()

	// Should still be able to read data written before close
	result := make([]byte, len(data))
	n, err := reader.Read(result)
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if n != len(data) {
		t.Fatalf("Read returned %d, expected %d", n, len(data))
	}

	// Next read should return EOF since buffer is closed and empty
	_, err = reader.Read(result)
	if err != io.EOF {
		t.Fatalf("Expected EOF, got: %v", err)
	}
}

// TestOutputBuffer_WriteAfterClose verifies that writes to a closed buffer
// return ErrClosed. This prevents data loss from undetected failed writes.
func TestOutputBuffer_WriteAfterClose(t *testing.T) {
	buf := NewOutputBuffer()
	buf.Close()

	_, err := buf.Write([]byte("test"))
	if err != ErrClosed {
		t.Fatalf("Expected ErrClosed, got: %v", err)
	}
}

// TestOutputBuffer_EmptyWrite verifies that empty writes are handled correctly.
// Empty writes should be no-ops that don't affect buffer state.
func TestOutputBuffer_EmptyWrite(t *testing.T) {
	buf := NewOutputBuffer()
	defer buf.Close()

	n, err := buf.Write([]byte{})
	if err != nil {
		t.Fatalf("Empty write failed: %v", err)
	}
	if n != 0 {
		t.Fatalf("Empty write returned %d, expected 0", n)
	}

	if buf.Len() != 0 {
		t.Fatalf("Buffer length %d, expected 0", buf.Len())
	}
}

// TestOutputBuffer_BinaryData verifies that the buffer correctly handles
// binary data including null bytes and control characters.
// This is critical since job output may be binary (not just text).
func TestOutputBuffer_BinaryData(t *testing.T) {
	buf := NewOutputBuffer()
	defer buf.Close()

	// Write binary data with null bytes, control characters, high bytes
	data := []byte{0x00, 0x01, 0x02, 0xFF, 0xFE, 0xFD, 0x00, 0x7F}
	buf.Write(data)

	reader := buf.Reader()
	result := make([]byte, len(data))
	n, err := reader.Read(result)
	if err != nil {
		t.Fatalf("Read failed: %v", err)
	}
	if n != len(data) {
		t.Fatalf("Read returned %d, expected %d", n, len(data))
	}
	if !bytes.Equal(result, data) {
		t.Fatalf("Binary data mismatch: got %v, expected %v", result, data)
	}
}

// TestBufferReader_ReadContext_Cancellation verifies that blocked reads
// can be interrupted by context cancellation. This is essential for
// implementing timeouts and graceful shutdown of streaming clients.
func TestBufferReader_ReadContext_Cancellation(t *testing.T) {
	buf := NewOutputBuffer()
	defer buf.Close()

	reader := buf.Reader()

	ctx, cancel := context.WithCancel(context.Background())

	// Start a read that will block (no data available)
	done := make(chan error, 1)
	go func() {
		result := make([]byte, 100)
		_, err := reader.ReadContext(ctx, result)
		done <- err
	}()

	// Give the goroutine time to start blocking on the condition variable
	time.Sleep(50 * time.Millisecond)

	// Cancel the context - should wake up the blocked reader
	cancel()

	// Verify read returns context error promptly
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("Expected context.Canceled, got: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not return after context cancellation")
	}
}

// TestTimestampedBuffer_WriteRead verifies basic chunk write and read operations.
// It ensures chunks preserve their data and timestamps correctly.
func TestTimestampedBuffer_WriteRead(t *testing.T) {
	buf := NewTimestampedBuffer()
	defer buf.Close()

	data1 := []byte("first chunk")
	data2 := []byte("second chunk")

	buf.Write(data1)
	time.Sleep(10 * time.Millisecond) // Ensure different timestamps
	buf.Write(data2)

	reader := buf.ChunkReader()

	// Read first chunk - should match first write
	chunk1, err := reader.ReadChunk()
	if err != nil {
		t.Fatalf("ReadChunk failed: %v", err)
	}
	if !bytes.Equal(chunk1.Data, data1) {
		t.Fatalf("First chunk mismatch: got %q, expected %q", chunk1.Data, data1)
	}

	// Read second chunk - should match second write
	chunk2, err := reader.ReadChunk()
	if err != nil {
		t.Fatalf("ReadChunk failed: %v", err)
	}
	if !bytes.Equal(chunk2.Data, data2) {
		t.Fatalf("Second chunk mismatch: got %q, expected %q", chunk2.Data, data2)
	}

	// Verify timestamps are ordered correctly
	if !chunk2.Timestamp.After(chunk1.Timestamp) {
		t.Fatal("Second timestamp should be after first")
	}
}

// TestTimestampedBuffer_ConcurrentReaders verifies that multiple concurrent
// readers each receive all chunks from a buffer. This simulates multiple
// gRPC clients streaming the same job's output simultaneously.
// Run with -race to detect any data races.
func TestTimestampedBuffer_ConcurrentReaders(t *testing.T) {
	buf := NewTimestampedBuffer()

	numChunks := 50
	numReaders := 3

	var wg sync.WaitGroup
	wg.Add(1 + numReaders)

	// Writer goroutine - simulates job producing output
	go func() {
		defer wg.Done()
		for i := 0; i < numChunks; i++ {
			buf.Write([]byte{byte(i)})
			time.Sleep(time.Millisecond) // Simulate realistic output timing
		}
		buf.Close() // Signal EOF to all readers
	}()

	// Reader goroutines - simulate multiple streaming clients
	results := make([]int, numReaders)
	for i := 0; i < numReaders; i++ {
		i := i // Capture loop variable for goroutine
		go func() {
			defer wg.Done()
			reader := buf.ChunkReader()
			count := 0
			for {
				_, err := reader.ReadChunk()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Errorf("Reader %d error: %v", i, err)
					break
				}
				count++
			}
			results[i] = count
		}()
	}

	wg.Wait()

	// Verify all readers received all chunks
	for i, count := range results {
		if count != numChunks {
			t.Errorf("Reader %d read %d chunks, expected %d", i, count, numChunks)
		}
	}
}

// TestChunkReader_ReadChunkContext_Cancellation verifies that blocked reads
// can be interrupted by context cancellation. This is critical for preventing
// deadlocks when gRPC clients disconnect during quiet periods.
func TestChunkReader_ReadChunkContext_Cancellation(t *testing.T) {
	buf := NewTimestampedBuffer()
	defer buf.Close()

	reader := buf.ChunkReader()

	ctx, cancel := context.WithCancel(context.Background())

	// Start a read that will block (no data available)
	done := make(chan error, 1)
	go func() {
		_, err := reader.ReadChunkContext(ctx)
		done <- err
	}()

	// Give the goroutine time to start blocking on the condition variable
	time.Sleep(50 * time.Millisecond)

	// Cancel the context - should wake up the blocked reader
	cancel()

	// Verify read returns context error promptly (not deadlock)
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("Expected context.Canceled, got: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Read did not return after context cancellation (deadlock detected)")
	}
}

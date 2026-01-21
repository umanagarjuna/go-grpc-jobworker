// Package buffer provides an efficient output buffer for job output streaming.
//
// This package implements a thread-safe buffer that supports:
//   - Multiple concurrent readers, each with independent read positions
//   - Efficient blocking reads using condition variables (no polling/busy-waiting)
//   - Support for both text and binary data
//   - Timestamped chunks for tracking when output was produced
//
// The buffer is designed for streaming job output where:
//   - A single writer (the job process) produces output
//   - Multiple readers (gRPC clients) consume output from the beginning
//   - Readers should block efficiently when caught up to the writer
//
// Example usage:
//
//	buf := buffer.NewTimestampedBuffer()
//	go func() {
//	    buf.Write([]byte("hello\n"))
//	    buf.Write([]byte("world\n"))
//	    buf.Close()
//	}()
//
//	reader := buf.ChunkReader()
//	for {
//	    chunk, err := reader.ReadChunk()
//	    if err == io.EOF {
//	        break
//	    }
//	    fmt.Print(string(chunk.Data))
//	}
package buffer

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

// ErrClosed is returned when write operations are attempted on a closed buffer.
// Read operations will continue to work until all data is consumed, then return io.EOF.
var ErrClosed = errors.New("buffer is closed")

// OutputBuffer stores job output and allows multiple concurrent readers.
// Each reader maintains its own position and receives data from the start.
//
// Thread Safety:
//   - Write and Close operations are protected by a mutex
//   - Multiple readers can read concurrently
//   - Writers signal readers via condition variable when new data arrives
//
// Memory Model:
//   - Data is stored in a single growing byte slice
//   - Each reader tracks its position independently
//   - Data is never removed; readers can always start from the beginning
type OutputBuffer struct {
	mu     sync.RWMutex // Protects all fields below
	cond   *sync.Cond   // Signals readers when new data is available or buffer closes
	data   []byte       // Accumulated output data
	closed bool         // True when no more writes will occur
}

// NewOutputBuffer creates a new output buffer ready for use.
// The buffer starts with a small initial capacity that grows as needed.
func NewOutputBuffer() *OutputBuffer {
	b := &OutputBuffer{
		data: make([]byte, 0, 4096), // Initial capacity of 4KB, grows automatically
	}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// Write appends data to the buffer and notifies all waiting readers.
// This method implements the io.Writer interface.
//
// The write is atomic - either all data is written or none.
// All waiting readers are notified via Broadcast() after the write.
//
// Returns ErrClosed if the buffer has been closed.
func (b *OutputBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return 0, ErrClosed
	}

	b.data = append(b.data, p...)
	b.cond.Broadcast() // Wake up all waiting readers

	return len(p), nil
}

// Close marks the buffer as closed, preventing further writes.
// Readers will receive io.EOF after consuming all existing data.
//
// Close is idempotent - calling it multiple times is safe.
// All waiting readers are woken up to check for EOF.
func (b *OutputBuffer) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.closed = true
	b.cond.Broadcast() // Wake up readers so they can see EOF

	return nil
}

// Reader creates a new BufferReader starting from position 0.
// Each reader maintains its own independent read position.
// Multiple readers can be created and used concurrently.
func (b *OutputBuffer) Reader() *BufferReader {
	return &BufferReader{
		buf: b,
		pos: 0,
	}
}

// Len returns the current total size of data in the buffer.
// This is the amount of data written since creation.
func (b *OutputBuffer) Len() int {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.data)
}

// IsClosed returns true if the buffer has been closed.
// A closed buffer will not accept new writes but can still be read.
func (b *OutputBuffer) IsClosed() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.closed
}

// BufferReader provides sequential read access to an OutputBuffer.
// Each reader maintains its own position and starts from the beginning.
//
// BufferReader implements io.Reader and provides blocking reads that
// wait efficiently for new data using condition variables.
//
// Thread Safety: BufferReader is safe for use by a single goroutine.
// Create separate readers for concurrent access.
type BufferReader struct {
	buf       *OutputBuffer // The underlying buffer being read
	pos       int           // Current read position in buf.data
	cancelled bool          // True if the reader has been cancelled
}

// Read reads up to len(p) bytes from the buffer into p.
// This method implements the io.Reader interface.
//
// Blocking Behavior:
//   - If data is available, returns immediately with available data
//   - If no data is available and buffer is open, blocks until data arrives
//   - If no data is available and buffer is closed, returns io.EOF
//   - If reader has been cancelled, returns context.Canceled
//
// The read is efficient - it uses condition variables to wait for new data
// rather than polling or busy-waiting.
func (r *BufferReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	r.buf.mu.Lock()
	defer r.buf.mu.Unlock()

	// Wait until there's data to read, buffer is closed, or cancelled
	// This is the key to efficient blocking - we sleep on the condition
	// variable and are woken up only when new data arrives
	for r.pos >= len(r.buf.data) && !r.buf.closed && !r.cancelled {
		r.buf.cond.Wait()
	}

	// Check if reader was cancelled
	if r.cancelled {
		return 0, context.Canceled
	}

	// Check if we've reached the end (buffer closed and all data read)
	if r.pos >= len(r.buf.data) {
		if r.buf.closed {
			return 0, io.EOF
		}
		return 0, nil
	}

	// Copy available data to the output slice
	n := copy(p, r.buf.data[r.pos:])
	r.pos += n

	return n, nil
}

// ReadContext reads data with context cancellation support.
// This allows reads to be interrupted when the context is cancelled,
// which is essential for implementing timeouts and graceful shutdown.
//
// If the context is cancelled while waiting for data, returns ctx.Err().
// If data is available, returns the data regardless of context state.
func (r *BufferReader) ReadContext(ctx context.Context, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	// Use a channel to coordinate between the blocking read and context
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)

	// Start a goroutine to perform the blocking read
	go func() {
		n, err := r.Read(p)
		done <- result{n, err}
	}()

	select {
	case <-ctx.Done():
		// Context cancelled - set cancelled flag and wake up the blocked reader
		r.buf.mu.Lock()
		r.cancelled = true
		r.buf.mu.Unlock()
		r.buf.cond.Broadcast()
		// Wait for the goroutine to finish to avoid goroutine leak
		<-done
		return 0, ctx.Err()
	case res := <-done:
		return res.n, res.err
	}
}

// Position returns the current read position in the buffer.
// This indicates how many bytes have been read so far.
func (r *BufferReader) Position() int {
	r.buf.mu.RLock()
	defer r.buf.mu.RUnlock()
	return r.pos
}

// Chunk represents a piece of output data with its capture timestamp.
// This is used by TimestampedBuffer to track when each piece of output was produced.
type Chunk struct {
	Data      []byte    // The raw output data (may be text or binary)
	Timestamp time.Time // When this chunk was written to the buffer
}

// TimestampedBuffer stores output in discrete chunks, each with a timestamp.
// This is the primary buffer type used for job output streaming, as it allows
// clients to know when each piece of output was produced.
//
// Unlike OutputBuffer which stores raw bytes, TimestampedBuffer preserves
// the write boundaries and timestamps, which is useful for:
//   - Displaying timestamps alongside output
//   - Replaying output with original timing
//   - Distinguishing separate write operations
//
// Thread Safety: All methods are safe for concurrent use.
type TimestampedBuffer struct {
	mu     sync.RWMutex // Protects all fields below
	cond   *sync.Cond   // Signals readers when new chunks arrive or buffer closes
	chunks []Chunk      // Ordered list of output chunks
	closed bool         // True when no more writes will occur
}

// NewTimestampedBuffer creates a new timestamped buffer ready for use.
// The buffer starts with capacity for 64 chunks and grows as needed.
func NewTimestampedBuffer() *TimestampedBuffer {
	b := &TimestampedBuffer{
		chunks: make([]Chunk, 0, 64), // Initial capacity for 64 chunks
	}
	b.cond = sync.NewCond(&b.mu)
	return b
}

// Write appends data as a new timestamped chunk.
// This method implements the io.Writer interface.
//
// Each call to Write creates a new Chunk with the current timestamp.
// The data is copied to avoid issues if the caller reuses the slice.
//
// Returns ErrClosed if the buffer has been closed.
func (b *TimestampedBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.closed {
		return 0, ErrClosed
	}

	// Copy data to avoid issues if caller reuses the slice
	// This is important because the caller may modify p after Write returns
	data := make([]byte, len(p))
	copy(data, p)

	b.chunks = append(b.chunks, Chunk{
		Data:      data,
		Timestamp: time.Now(),
	})
	b.cond.Broadcast() // Notify all waiting readers

	return len(p), nil
}

// Close marks the buffer as closed, preventing further writes.
// Readers will receive io.EOF after consuming all existing chunks.
// Close is idempotent and safe to call multiple times.
func (b *TimestampedBuffer) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()

	b.closed = true
	b.cond.Broadcast() // Wake up readers so they can see EOF

	return nil
}

// ChunkReader creates a new reader starting from the first chunk.
// Each reader maintains its own position and can read independently.
// Multiple readers can be created for concurrent access.
func (b *TimestampedBuffer) ChunkReader() *ChunkReader {
	return &ChunkReader{
		buf: b,
		pos: 0,
	}
}

// IsClosed returns true if the buffer has been closed.
// A closed buffer will not accept new writes but can still be read.
func (b *TimestampedBuffer) IsClosed() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.closed
}

// ChunkReader provides sequential read access to a TimestampedBuffer.
// It reads chunks one at a time, preserving timestamps and write boundaries.
//
// Unlike BufferReader which provides byte-level access, ChunkReader
// returns complete chunks with their original timestamps.
//
// Thread Safety: ChunkReader is safe for use by a single goroutine.
// Create separate readers for concurrent access.
type ChunkReader struct {
	buf       *TimestampedBuffer // The underlying buffer being read
	pos       int                // Index of the next chunk to read
	cancelled bool               // True if the reader has been cancelled
}

// ReadChunk returns the next chunk from the buffer.
//
// Blocking Behavior:
//   - If chunks are available, returns immediately
//   - If no chunks are available and buffer is open, blocks until data arrives
//   - If no chunks are available and buffer is closed, returns io.EOF
//   - If reader has been cancelled, returns context.Canceled
//
// The returned Chunk contains a copy of the data, so it's safe to hold
// onto after the next ReadChunk call.
func (r *ChunkReader) ReadChunk() (Chunk, error) {
	r.buf.mu.Lock()
	defer r.buf.mu.Unlock()

	// Wait until there's a chunk to read, buffer is closed, or cancelled
	// Uses condition variable for efficient waiting
	for r.pos >= len(r.buf.chunks) && !r.buf.closed && !r.cancelled {
		r.buf.cond.Wait()
	}

	// Check if reader was cancelled
	if r.cancelled {
		return Chunk{}, context.Canceled
	}

	// Check if we've reached the end (buffer closed and all chunks read)
	if r.pos >= len(r.buf.chunks) {
		if r.buf.closed {
			return Chunk{}, io.EOF
		}
		return Chunk{}, nil
	}

	// Return the chunk and advance position
	chunk := r.buf.chunks[r.pos]
	r.pos++

	return chunk, nil
}

// ReadChunkContext reads a chunk with context cancellation support.
// This allows reads to be interrupted when the context is cancelled,
// which is essential for implementing timeouts and graceful shutdown.
//
// If the context is cancelled while waiting, returns ctx.Err().
// If a chunk is available, returns it regardless of context state.
func (r *ChunkReader) ReadChunkContext(ctx context.Context) (Chunk, error) {
	// Use a channel to coordinate between the blocking read and context
	type result struct {
		chunk Chunk
		err   error
	}
	done := make(chan result, 1)

	// Start a goroutine to perform the blocking read
	go func() {
		chunk, err := r.ReadChunk()
		done <- result{chunk, err}
	}()

	select {
	case <-ctx.Done():
		// Context cancelled - set cancelled flag and wake up the blocked reader
		r.buf.mu.Lock()
		r.cancelled = true
		r.buf.mu.Unlock()
		r.buf.cond.Broadcast()
		// Wait for the goroutine to finish to avoid goroutine leak
		<-done
		return Chunk{}, ctx.Err()
	case res := <-done:
		return res.chunk, res.err
	}
}

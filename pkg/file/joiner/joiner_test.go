// Copyright 2020 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package joiner_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	mrand "math/rand"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ethersphere/bee/v2/pkg/cac"
	"github.com/ethersphere/bee/v2/pkg/file/joiner"
	"github.com/ethersphere/bee/v2/pkg/file/pipeline/builder"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy/getter"
	"github.com/ethersphere/bee/v2/pkg/file/splitter"
	filetest "github.com/ethersphere/bee/v2/pkg/file/testing"
	"github.com/ethersphere/bee/v2/pkg/log"
	"github.com/ethersphere/bee/v2/pkg/storage"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	testingc "github.com/ethersphere/bee/v2/pkg/storage/testing"
	mockstorer "github.com/ethersphere/bee/v2/pkg/storer/mock"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/bee/v2/pkg/util/testutil"
	"github.com/ethersphere/bee/v2/pkg/util/testutil/pseudorand"
	"gitlab.com/nolash/go-mockbytes"
	"golang.org/x/sync/errgroup"
)

// nolint:paralleltest,tparallel,thelper

func TestJoiner_ErrReferenceLength(t *testing.T) {
	t.Parallel()

	store := inmemchunkstore.New()
	_, _, err := joiner.New(context.Background(), store, store, swarm.ZeroAddress, redundancy.DefaultDownloadLevel)

	if !errors.Is(err, storage.ErrReferenceLength) {
		t.Fatalf("expected ErrReferenceLength %x but got %v", swarm.ZeroAddress, err)
	}
}

// TestJoinerSingleChunk verifies that a newly created joiner returns the data stored
// in the store when the reference is one single chunk.
func TestJoinerSingleChunk(t *testing.T) {
	t.Parallel()

	store := inmemchunkstore.New()

	ctx := t.Context()

	// create the chunk to
	mockAddrHex := fmt.Sprintf("%064s", "2a")
	mockAddr := swarm.MustParseHexAddress(mockAddrHex)
	mockData := []byte("foo")
	mockDataLengthBytes := make([]byte, 8, 8+len(mockData))
	mockDataLengthBytes[0] = 0x03
	mockChunk := swarm.NewChunk(mockAddr, append(mockDataLengthBytes, mockData...))
	err := store.Put(ctx, mockChunk)
	if err != nil {
		t.Fatal(err)
	}

	// read back data and compare
	joinReader, l, err := joiner.New(ctx, store, store, mockAddr, redundancy.DefaultDownloadLevel)
	if err != nil {
		t.Fatal(err)
	}
	if l != int64(len(mockData)) {
		t.Fatalf("expected join data length %d, got %d", len(mockData), l)
	}
	joinData, err := io.ReadAll(joinReader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(joinData, mockData) {
		t.Fatalf("retrieved data '%x' not like original data '%x'", joinData, mockData)
	}
}

// TestJoinerDecryptingStore_NormalChunk verifies the mock store that uses
// the decrypting store manages to retrieve a normal chunk which is not encrypted
func TestJoinerDecryptingStore_NormalChunk(t *testing.T) {
	t.Parallel()

	st := inmemchunkstore.New()

	ctx := t.Context()

	// create the chunk to
	mockAddrHex := fmt.Sprintf("%064s", "2a")
	mockAddr := swarm.MustParseHexAddress(mockAddrHex)
	mockData := []byte("foo")
	mockDataLengthBytes := make([]byte, 8, 8+len(mockData))
	mockDataLengthBytes[0] = 0x03
	mockChunk := swarm.NewChunk(mockAddr, append(mockDataLengthBytes, mockData...))
	err := st.Put(ctx, mockChunk)
	if err != nil {
		t.Fatal(err)
	}

	// read back data and compare
	joinReader, l, err := joiner.New(ctx, st, st, mockAddr, redundancy.DefaultDownloadLevel)
	if err != nil {
		t.Fatal(err)
	}
	if l != int64(len(mockData)) {
		t.Fatalf("expected join data length %d, got %d", len(mockData), l)
	}
	joinData, err := io.ReadAll(joinReader)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(joinData, mockData) {
		t.Fatalf("retrieved data '%x' not like original data '%x'", joinData, mockData)
	}
}

// TestJoinerWithReference verifies that a chunk reference is correctly resolved
// and the underlying data is returned.
func TestJoinerWithReference(t *testing.T) {
	t.Parallel()

	st := inmemchunkstore.New()

	ctx := t.Context()

	// create root chunk and two data chunks referenced in the root chunk
	rootChunk := filetest.GenerateTestRandomFileChunk(swarm.ZeroAddress, swarm.ChunkSize*2, swarm.SectionSize*2)
	err := st.Put(ctx, rootChunk)
	if err != nil {
		t.Fatal(err)
	}

	firstAddress := swarm.NewAddress(rootChunk.Data()[8 : swarm.SectionSize+8])
	firstChunk := filetest.GenerateTestRandomFileChunk(firstAddress, swarm.ChunkSize, swarm.ChunkSize)
	err = st.Put(ctx, firstChunk)
	if err != nil {
		t.Fatal(err)
	}

	secondAddress := swarm.NewAddress(rootChunk.Data()[swarm.SectionSize+8:])
	secondChunk := filetest.GenerateTestRandomFileChunk(secondAddress, swarm.ChunkSize, swarm.ChunkSize)
	err = st.Put(ctx, secondChunk)
	if err != nil {
		t.Fatal(err)
	}

	// read back data and compare
	joinReader, l, err := joiner.New(ctx, st, st, rootChunk.Address(), redundancy.DefaultDownloadLevel)
	if err != nil {
		t.Fatal(err)
	}
	if l != int64(swarm.ChunkSize*2) {
		t.Fatalf("expected join data length %d, got %d", swarm.ChunkSize*2, l)
	}

	resultBuffer := make([]byte, swarm.ChunkSize)
	n, err := joinReader.Read(resultBuffer)
	if err != nil {
		t.Fatal(err)
	}
	if n != len(resultBuffer) {
		t.Fatalf("expected read count %d, got %d", len(resultBuffer), n)
	}
	if !bytes.Equal(resultBuffer, firstChunk.Data()[8:]) {
		t.Fatalf("expected resultbuffer %v, got %v", resultBuffer, firstChunk.Data()[:len(resultBuffer)])
	}
}

func TestJoinerMalformed(t *testing.T) {
	t.Parallel()

	store := inmemchunkstore.New()

	ctx := t.Context()

	subTrie := []byte{8085: 1}
	pb := builder.NewPipelineBuilder(ctx, store, false, 0)
	c1addr, _ := builder.FeedPipeline(ctx, pb, bytes.NewReader(subTrie))

	chunk2 := testingc.GenerateTestRandomChunk()
	err := store.Put(ctx, chunk2)
	if err != nil {
		t.Fatal(err)
	}

	// root chunk
	rootChunkData := make([]byte, 8+64)
	binary.LittleEndian.PutUint64(rootChunkData[:8], uint64(swarm.ChunkSize*2))

	copy(rootChunkData[8:], c1addr.Bytes())
	copy(rootChunkData[8+32:], chunk2.Address().Bytes())

	rootChunk, err := cac.NewWithDataSpan(rootChunkData)
	if err != nil {
		t.Fatal(err)
	}

	err = store.Put(ctx, rootChunk)
	if err != nil {
		t.Fatal(err)
	}

	joinReader, _, err := joiner.New(ctx, store, store, rootChunk.Address(), redundancy.DefaultDownloadLevel)
	if err != nil {
		t.Fatal(err)
	}

	resultBuffer := make([]byte, swarm.ChunkSize)
	_, err = joinReader.Read(resultBuffer)
	if !errors.Is(err, joiner.ErrMalformedTrie) {
		t.Fatalf("expected %v, got %v", joiner.ErrMalformedTrie, err)
	}
}

func TestEncryptDecrypt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		chunkLength int
	}{
		{10},
		{100},
		{1000},
		{4095},
		{4096},
		{4097},
		{1000000},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("Encrypt %d bytes", tt.chunkLength), func(t *testing.T) {
			t.Parallel()

			store := inmemchunkstore.New()

			g := mockbytes.New(0, mockbytes.MockTypeStandard).WithModulus(255)
			testData, err := g.SequentialBytes(tt.chunkLength)
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			pipe := builder.NewPipelineBuilder(ctx, store, true, 0)
			testDataReader := bytes.NewReader(testData)
			resultAddress, err := builder.FeedPipeline(ctx, pipe, testDataReader)
			if err != nil {
				t.Fatal(err)
			}
			reader, l, err := joiner.New(context.Background(), store, store, resultAddress, redundancy.DefaultDownloadLevel)
			if err != nil {
				t.Fatal(err)
			}

			if l != int64(len(testData)) {
				t.Fatalf("expected join data length %d, got %d", len(testData), l)
			}

			totalGot := make([]byte, tt.chunkLength)
			index := 0
			resultBuffer := make([]byte, swarm.ChunkSize)

			for index < tt.chunkLength {
				n, err := reader.Read(resultBuffer)
				if err != nil && !errors.Is(err, io.EOF) {
					t.Fatal(err)
				}
				copy(totalGot[index:], resultBuffer[:n])
				index += n
			}

			if !bytes.Equal(testData, totalGot) {
				t.Fatal("input data and output data does not match")
			}
		})
	}
}

func TestSeek(t *testing.T) {
	t.Parallel()

	seed := time.Now().UnixNano()

	for _, tc := range []struct {
		name string
		size int64
	}{
		{
			name: "one byte",
			size: 1,
		},
		{
			name: "a few bytes",
			size: 10,
		},
		{
			name: "a few bytes more",
			size: 65,
		},
		{
			name: "almost a chunk",
			size: 4095,
		},
		{
			name: "one chunk",
			size: swarm.ChunkSize,
		},
		{
			name: "a few chunks",
			size: 10 * swarm.ChunkSize,
		},
		{
			name: "a few chunks and a change",
			size: 10*swarm.ChunkSize + 84,
		},
		{
			name: "a few chunks more",
			size: 2*swarm.ChunkSize*swarm.ChunkSize + 1000,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			store := inmemchunkstore.New()
			testutil.CleanupCloser(t, store)

			data := testutil.RandBytesWithSeed(t, int(tc.size), seed)
			s := splitter.NewSimpleSplitter(store)
			addr, err := s.Split(ctx, io.NopCloser(bytes.NewReader(data)), tc.size, false)
			if err != nil {
				t.Fatal(err)
			}

			j, _, err := joiner.New(ctx, store, store, addr, redundancy.DefaultDownloadLevel)
			if err != nil {
				t.Fatal(err)
			}

			validateRead := func(t *testing.T, name string, i int) {
				t.Helper()

				got := make([]byte, swarm.ChunkSize)
				count, err := j.Read(got)
				if err != nil {
					t.Fatal(err)
				}
				if count == 0 {
					t.Errorf("read with seek from %s to %v: got count 0", name, i)
				}
				got = got[:count]
				want := data[i : i+count]
				if !bytes.Equal(got, want) {
					t.Fatal("data mismatch")
				}
			}

			// seek to 10 random locations
			for i := int64(0); i < 10 && i < tc.size; i++ {
				exp := mrand.Int63n(tc.size)
				n, err := j.Seek(exp, io.SeekStart)
				if err != nil {
					t.Fatal(err)
				}
				if n != exp {
					t.Errorf("seek to %v from start, want %v", n, exp)
				}

				validateRead(t, "start", int(n))
			}
			if _, err := j.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}

			// seek to all possible locations from current position
			for i := int64(1); i < 10 && i < tc.size; i++ {
				exp := mrand.Int63n(tc.size)
				n, err := j.Seek(exp, io.SeekCurrent)
				if err != nil {
					t.Fatal(err)
				}
				if n != exp {
					t.Errorf("seek to %v from current, want %v", n, exp)
				}

				validateRead(t, "current", int(n))
				if _, err := j.Seek(0, io.SeekStart); err != nil {
					t.Fatal(err)
				}

			}
			if _, err := j.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}

			// seek to 10 random locations from end
			for i := int64(1); i < 10; i++ {
				exp := mrand.Int63n(tc.size)
				if exp == 0 {
					exp = 1
				}
				n, err := j.Seek(exp, io.SeekEnd)
				if err != nil {
					t.Fatalf("seek from end, exp %d size %d error: %v", exp, tc.size, err)
				}
				want := tc.size - exp
				if n != want {
					t.Errorf("seek to %v from end, want %v, size %v, exp %v", n, want, tc.size, exp)
				}

				validateRead(t, "end", int(n))
			}
			if _, err := j.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			// seek overflow for a few bytes
			for i := int64(1); i < 5; i++ {
				n, err := j.Seek(tc.size+i, io.SeekStart)
				if !errors.Is(err, io.EOF) {
					t.Errorf("seek overflow to %v: got error %v, want %v", i, err, io.EOF)
				}

				if n != 0 {
					t.Errorf("seek overflow to %v: got %v, want 0", i, n)
				}
			}
		})
	}
}

// TestPrefetch tests that prefetching chunks is made to fill up the read buffer
func TestPrefetch(t *testing.T) {
	t.Parallel()

	seed := time.Now().UnixNano()

	for _, tc := range []struct {
		name       string
		size       int64
		bufferSize int
		readOffset int64
		expRead    int
	}{
		{
			name:       "one byte",
			size:       1,
			bufferSize: 1,
			readOffset: 0,
			expRead:    1,
		},
		{
			name:       "one byte",
			size:       1,
			bufferSize: 10,
			readOffset: 0,
			expRead:    1,
		},
		{
			name:       "ten bytes",
			size:       10,
			bufferSize: 5,
			readOffset: 0,
			expRead:    5,
		},
		{
			name:       "thousand bytes",
			size:       1000,
			bufferSize: 100,
			readOffset: 0,
			expRead:    100,
		},
		{
			name:       "thousand bytes",
			size:       1000,
			bufferSize: 100,
			readOffset: 900,
			expRead:    100,
		},
		{
			name:       "thousand bytes",
			size:       1000,
			bufferSize: 100,
			readOffset: 800,
			expRead:    100,
		},
		{
			name:       "one chunk",
			size:       4096,
			bufferSize: 4096,
			readOffset: 0,
			expRead:    4096,
		},
		{
			name:       "one chunk minus a few",
			size:       4096,
			bufferSize: 4093,
			readOffset: 0,
			expRead:    4093,
		},
		{
			name:       "one chunk minus a few",
			size:       4096,
			bufferSize: 4093,
			readOffset: 3,
			expRead:    4093,
		},
		{
			name:       "one byte at the end",
			size:       4096,
			bufferSize: 1,
			readOffset: 4095,
			expRead:    1,
		},
		{
			name:       "one byte at the end",
			size:       8192,
			bufferSize: 1,
			readOffset: 8191,
			expRead:    1,
		},
		{
			name:       "one byte at the end",
			size:       8192,
			bufferSize: 1,
			readOffset: 8190,
			expRead:    1,
		},
		{
			name:       "one byte at the end",
			size:       100000,
			bufferSize: 1,
			readOffset: 99999,
			expRead:    1,
		},
		{
			name:       "10kb",
			size:       10000,
			bufferSize: 5,
			readOffset: 5,
			expRead:    5,
		},

		{
			name:       "10kb",
			size:       10000,
			bufferSize: 1500,
			readOffset: 5,
			expRead:    1500,
		},

		{
			name:       "100kb",
			size:       100000,
			bufferSize: 8000,
			readOffset: 100,
			expRead:    8000,
		},

		{
			name:       "100kb",
			size:       100000,
			bufferSize: 80000,
			readOffset: 100,
			expRead:    80000,
		},

		{
			name:       "10megs",
			size:       10000000,
			bufferSize: 8000,
			readOffset: 990000,
			expRead:    8000,
		},
		{
			name:       "10megs",
			size:       10000000,
			bufferSize: 80000,
			readOffset: 900000,
			expRead:    80000,
		},
		{
			name:       "10megs",
			size:       10000000,
			bufferSize: 8000000,
			readOffset: 900000,
			expRead:    8000000,
		},
		{
			name:       "10megs",
			size:       1000000,
			bufferSize: 2000000,
			readOffset: 900000,
			expRead:    100000,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()

			store := inmemchunkstore.New()
			testutil.CleanupCloser(t, store)

			data := testutil.RandBytesWithSeed(t, int(tc.size), seed)
			s := splitter.NewSimpleSplitter(store)
			addr, err := s.Split(ctx, io.NopCloser(bytes.NewReader(data)), tc.size, false)
			if err != nil {
				t.Fatal(err)
			}

			j, _, err := joiner.New(ctx, store, store, addr, redundancy.DefaultDownloadLevel)
			if err != nil {
				t.Fatal(err)
			}
			b := make([]byte, tc.bufferSize)
			n, err := j.ReadAt(b, tc.readOffset)
			if err != nil {
				t.Fatal(err)
			}
			if n != tc.expRead {
				t.Errorf("read %d bytes out of %d", n, tc.expRead)
			}
			ro := int(tc.readOffset)
			if !bytes.Equal(b[:n], data[ro:ro+n]) {
				t.Error("buffer does not match generated data")
			}
		})
	}
}

func TestJoinerReadAt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := inmemchunkstore.New()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		// create root chunk with 2 references and the referenced data chunks
		rootChunk := filetest.GenerateTestRandomFileChunk(swarm.ZeroAddress, swarm.ChunkSize*2, swarm.SectionSize*2)
		err := store.Put(ctx, rootChunk)
		if err != nil {
			t.Fatal(err)
		}

		firstAddress := swarm.NewAddress(rootChunk.Data()[8 : swarm.SectionSize+8])
		firstChunk := filetest.GenerateTestRandomFileChunk(firstAddress, swarm.ChunkSize, swarm.ChunkSize)
		err = store.Put(ctx, firstChunk)
		if err != nil {
			t.Fatal(err)
		}

		secondAddress := swarm.NewAddress(rootChunk.Data()[swarm.SectionSize+8:])
		secondChunk := filetest.GenerateTestRandomFileChunk(secondAddress, swarm.ChunkSize, swarm.ChunkSize)
		err = store.Put(ctx, secondChunk)
		if err != nil {
			t.Fatal(err)
		}

		j, _, err := joiner.New(ctx, store, store, rootChunk.Address(), redundancy.DefaultDownloadLevel)
		if err != nil {
			t.Fatal(err)
		}

		b := make([]byte, swarm.ChunkSize)
		_, err = j.ReadAt(b, swarm.ChunkSize)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(b, secondChunk.Data()[8:]) {
			t.Fatal("data read at offset not equal to expected chunk")
		}
	})
}

// TestJoinerOneLevel tests the retrieval of two data chunks immediately
// below the root chunk level. It verifies that the joiner correctly reads
// and returns data from both chunks in sequence and handles EOF properly.
func TestJoinerOneLevel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := inmemchunkstore.New()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		// create root chunk with 2 references and the referenced data chunks
		rootChunk := filetest.GenerateTestRandomFileChunk(swarm.ZeroAddress, swarm.ChunkSize*2, swarm.SectionSize*2)
		err := store.Put(ctx, rootChunk)
		if err != nil {
			t.Fatal(err)
		}

		firstAddress := swarm.NewAddress(rootChunk.Data()[8 : swarm.SectionSize+8])
		firstChunk := filetest.GenerateTestRandomFileChunk(firstAddress, swarm.ChunkSize, swarm.ChunkSize)
		err = store.Put(ctx, firstChunk)
		if err != nil {
			t.Fatal(err)
		}

		secondAddress := swarm.NewAddress(rootChunk.Data()[swarm.SectionSize+8:])
		secondChunk := filetest.GenerateTestRandomFileChunk(secondAddress, swarm.ChunkSize, swarm.ChunkSize)
		err = store.Put(ctx, secondChunk)
		if err != nil {
			t.Fatal(err)
		}

		j, _, err := joiner.New(ctx, store, store, rootChunk.Address(), redundancy.DefaultDownloadLevel)
		if err != nil {
			t.Fatal(err)
		}

		// verify first chunk content
		outBuffer := make([]byte, swarm.ChunkSize)
		c, err := j.Read(outBuffer)
		if err != nil {
			t.Fatal(err)
		}
		if c != swarm.ChunkSize {
			t.Fatalf("expected firstchunk read count %d, got %d", swarm.ChunkSize, c)
		}
		if !bytes.Equal(outBuffer, firstChunk.Data()[8:]) {
			t.Fatalf("firstchunk data mismatch, expected %x, got %x", outBuffer, firstChunk.Data()[8:])
		}

		// verify second chunk content
		c, err = j.Read(outBuffer)
		if err != nil {
			t.Fatal(err)
		}
		if c != swarm.ChunkSize {
			t.Fatalf("expected secondchunk read count %d, got %d", swarm.ChunkSize, c)
		}
		if !bytes.Equal(outBuffer, secondChunk.Data()[8:]) {
			t.Fatalf("secondchunk data mismatch, expected %x, got %x", outBuffer, secondChunk.Data()[8:])
		}

		// verify EOF is returned also after first time it is returned
		_, err = j.Read(outBuffer)
		if !errors.Is(err, io.EOF) {
			t.Fatal("expected io.EOF")
		}

		_, err = j.Read(outBuffer)
		if !errors.Is(err, io.EOF) {
			t.Fatal("expected io.EOF")
		}
	})
}

// TestJoinerTwoLevelsAcrossChunk tests the retrieval of data chunks below
// first intermediate level across two intermediate chunks.
// Last chunk has sub-chunk length.
func TestJoinerTwoLevelsAcrossChunk(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := inmemchunkstore.New()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		// create root chunk with 2 references and two intermediate chunks with references
		rootChunk := filetest.GenerateTestRandomFileChunk(swarm.ZeroAddress, swarm.ChunkSize*swarm.Branches+42, swarm.SectionSize*2)
		err := store.Put(ctx, rootChunk)
		if err != nil {
			t.Fatal(err)
		}

		firstAddress := swarm.NewAddress(rootChunk.Data()[8 : swarm.SectionSize+8])
		firstChunk := filetest.GenerateTestRandomFileChunk(firstAddress, swarm.ChunkSize*swarm.Branches, swarm.ChunkSize)
		err = store.Put(ctx, firstChunk)
		if err != nil {
			t.Fatal(err)
		}

		secondAddress := swarm.NewAddress(rootChunk.Data()[swarm.SectionSize+8:])
		secondChunk := filetest.GenerateTestRandomFileChunk(secondAddress, 42, swarm.SectionSize)
		err = store.Put(ctx, secondChunk)
		if err != nil {
			t.Fatal(err)
		}

		// create 128+1 chunks for all references in the intermediate chunks
		cursor := 8
		for range swarm.Branches {
			chunkAddressBytes := firstChunk.Data()[cursor : cursor+swarm.SectionSize]
			chunkAddress := swarm.NewAddress(chunkAddressBytes)
			ch := filetest.GenerateTestRandomFileChunk(chunkAddress, swarm.ChunkSize, swarm.ChunkSize)
			err := store.Put(ctx, ch)
			if err != nil {
				t.Fatal(err)
			}
			cursor += swarm.SectionSize
		}
		chunkAddressBytes := secondChunk.Data()[8:]
		chunkAddress := swarm.NewAddress(chunkAddressBytes)
		ch := filetest.GenerateTestRandomFileChunk(chunkAddress, 42, 42)
		err = store.Put(ctx, ch)
		if err != nil {
			t.Fatal(err)
		}

		j, _, err := joiner.New(ctx, store, store, rootChunk.Address(), redundancy.DefaultDownloadLevel)
		if err != nil {
			t.Fatal(err)
		}

		// read back all the chunks and verify
		b := make([]byte, swarm.ChunkSize)
		for i := range swarm.Branches {
			c, err := j.Read(b)
			if err != nil {
				t.Fatal(err)
			}
			if c != swarm.ChunkSize {
				t.Fatalf("chunk %d expected read %d bytes; got %d", i, swarm.ChunkSize, c)
			}
		}
		c, err := j.Read(b)
		if err != nil {
			t.Fatal(err)
		}
		if c != 42 {
			t.Fatalf("last chunk expected read %d bytes; got %d", 42, c)
		}
	})
}

func TestJoinerIterateChunkAddresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := inmemchunkstore.New()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()

		// create root chunk with 2 references and the referenced data chunks
		rootChunk := filetest.GenerateTestRandomFileChunk(swarm.ZeroAddress, swarm.ChunkSize*2, swarm.SectionSize*2)
		err := store.Put(ctx, rootChunk)
		if err != nil {
			t.Fatal(err)
		}

		firstAddress := swarm.NewAddress(rootChunk.Data()[8 : swarm.SectionSize+8])
		firstChunk := filetest.GenerateTestRandomFileChunk(firstAddress, swarm.ChunkSize, swarm.ChunkSize)
		err = store.Put(ctx, firstChunk)
		if err != nil {
			t.Fatal(err)
		}

		secondAddress := swarm.NewAddress(rootChunk.Data()[swarm.SectionSize+8:])
		secondChunk := filetest.GenerateTestRandomFileChunk(secondAddress, swarm.ChunkSize, swarm.ChunkSize)
		err = store.Put(ctx, secondChunk)
		if err != nil {
			t.Fatal(err)
		}

		createdAddresses := []swarm.Address{rootChunk.Address(), firstAddress, secondAddress}

		j, _, err := joiner.New(ctx, store, store, rootChunk.Address(), redundancy.DefaultDownloadLevel)
		if err != nil {
			t.Fatal(err)
		}

		foundAddresses := make(map[string]struct{})
		var foundAddressesMu sync.Mutex

		err = j.IterateChunkAddresses(func(addr swarm.Address) error {
			foundAddressesMu.Lock()
			defer foundAddressesMu.Unlock()

			foundAddresses[addr.String()] = struct{}{}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		if len(createdAddresses) != len(foundAddresses) {
			t.Fatalf("expected to find %d addresses, got %d", len(createdAddresses), len(foundAddresses))
		}

		checkAddressFound := func(t *testing.T, foundAddresses map[string]struct{}, address swarm.Address) {
			t.Helper()

			if _, ok := foundAddresses[address.String()]; !ok {
				t.Fatalf("expected address %s not found", address.String())
			}
		}

		for _, createdAddress := range createdAddresses {
			checkAddressFound(t, foundAddresses, createdAddress)
		}
	})
}

func TestJoinerIterateChunkAddresses_Encrypted(t *testing.T) {
	t.Parallel()

	store := inmemchunkstore.New()

	g := mockbytes.New(0, mockbytes.MockTypeStandard).WithModulus(255)
	testData, err := g.SequentialBytes(10000)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	pipe := builder.NewPipelineBuilder(ctx, store, true, 0)
	testDataReader := bytes.NewReader(testData)
	resultAddress, err := builder.FeedPipeline(ctx, pipe, testDataReader)
	if err != nil {
		t.Fatal(err)
	}
	j, l, err := joiner.New(context.Background(), store, store, resultAddress, redundancy.DefaultDownloadLevel)
	if err != nil {
		t.Fatal(err)
	}

	if l != int64(len(testData)) {
		t.Fatalf("expected join data length %d, got %d", len(testData), l)
	}

	foundAddresses := make(map[string]struct{})
	var foundAddressesMu sync.Mutex

	err = j.IterateChunkAddresses(func(addr swarm.Address) error {
		foundAddressesMu.Lock()
		defer foundAddressesMu.Unlock()

		foundAddresses[addr.String()] = struct{}{}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if l := len(foundAddresses); l != 4 {
		t.Fatalf("got %d addresses, want 4", l)
	}

	for v := range foundAddresses {
		// this is 64 because 32 bytes hex is 64 chars
		if len(v) != 64 {
			t.Fatalf("got wrong ref size %d, %s", len(v), v)
		}
	}
}

type mockPutter struct {
	storage.ChunkStore
	shards, parities chan swarm.Chunk
	done             chan struct{}
	mu               sync.Mutex
}

func newMockPutter(store storage.ChunkStore, shardCnt, parityCnt int) *mockPutter {
	return &mockPutter{
		ChunkStore: store,
		done:       make(chan struct{}, 1),
		shards:     make(chan swarm.Chunk, shardCnt),
		parities:   make(chan swarm.Chunk, parityCnt),
	}
}

func (m *mockPutter) Put(ctx context.Context, ch swarm.Chunk) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.shards) < cap(m.shards) {
		m.shards <- ch
		return nil
	}
	if len(m.parities) < cap(m.parities) {
		m.parities <- ch
		return nil
	}
	err := m.ChunkStore.Put(ctx, ch) // use passed context
	select {
	case m.done <- struct{}{}:
	default:
	}
	return err
}

func (m *mockPutter) wait(ctx context.Context) {
	select {
	case <-m.done:
	case <-ctx.Done():
	}
	m.mu.Lock()
	close(m.parities)
	close(m.shards)
	m.mu.Unlock()
}

func (m *mockPutter) store(cnt int) error {
	n := 0
	m.mu.Lock()
	defer m.mu.Unlock()
	for ch := range m.parities {
		if err := m.ChunkStore.Put(context.Background(), ch); err != nil {
			return err
		}
		n++
		if n == cnt {
			return nil
		}
	}
	for ch := range m.shards {
		if err := m.ChunkStore.Put(context.Background(), ch); err != nil {
			return err
		}
		n++
		if n == cnt {
			break
		}
	}
	return nil
}

// nolint:thelper
func TestJoinerRedundancy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		rLevel       redundancy.Level
		encryptChunk bool
	}{
		{
			redundancy.MEDIUM,
			false,
		},
		{
			redundancy.MEDIUM,
			true,
		},
		{
			redundancy.STRONG,
			false,
		},
		{
			redundancy.STRONG,
			true,
		},
		{
			redundancy.INSANE,
			false,
		},
		{
			redundancy.INSANE,
			true,
		},
		{
			redundancy.PARANOID,
			false,
		},
		{
			redundancy.PARANOID,
			true,
		},
	} {
		t.Run(fmt.Sprintf("redundancy=%d encryption=%t", tc.rLevel, tc.encryptChunk), func(t *testing.T) {
			ctx := t.Context()
			shardCnt := tc.rLevel.GetMaxShards()
			parityCnt := tc.rLevel.GetParities(shardCnt)
			if tc.encryptChunk {
				shardCnt = tc.rLevel.GetMaxEncShards()
				parityCnt = tc.rLevel.GetEncParities(shardCnt)
			}
			store := inmemchunkstore.New()
			putter := newMockPutter(store, shardCnt, parityCnt)
			pipe := builder.NewPipelineBuilder(ctx, putter, tc.encryptChunk, tc.rLevel)
			dataChunks := make([]swarm.Chunk, shardCnt)
			chunkSize := swarm.ChunkSize
			size := chunkSize
			for i := 0; i < shardCnt; i++ {
				if i == shardCnt-1 {
					size = 5
				}
				chunkData := make([]byte, size)
				_, err := io.ReadFull(rand.Reader, chunkData)
				if err != nil {
					t.Fatal(err)
				}
				dataChunks[i], err = cac.New(chunkData)
				if err != nil {
					t.Fatal(err)
				}
				_, err = pipe.Write(chunkData)
				if err != nil {
					t.Fatal(err)
				}
			}

			// reader init
			sum, err := pipe.Sum()
			if err != nil {
				t.Fatal(err)
			}
			swarmAddr := swarm.NewAddress(sum)
			putter.wait(ctx)
			_, err = store.Get(ctx, swarm.NewAddress(sum[:swarm.HashSize]))
			if err != nil {
				t.Fatal(err)
			}
			// all data can be read back
			readCheck := func(t *testing.T, expErr error) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				decodeTimeoutStr := time.Second.String()
				fallback := true
				s := getter.RACE

				ctx, err := getter.SetConfigInContext(ctx, &s, &fallback, &decodeTimeoutStr, log.Noop)
				if err != nil {
					t.Fatal(err)
				}

				joinReader, rootSpan, err := joiner.New(ctx, store, store, swarmAddr, redundancy.DefaultDownloadLevel)
				if err != nil {
					t.Fatal(err)
				}
				// sanity checks
				expectedRootSpan := chunkSize*(shardCnt-1) + 5
				if int64(expectedRootSpan) != rootSpan {
					t.Fatalf("Expected root span %d. Got: %d", expectedRootSpan, rootSpan)
				}
				i := 0
				eg, ectx := errgroup.WithContext(ctx)

			scnt:
				for ; i < shardCnt; i++ {
					select {
					case <-ectx.Done():
						break scnt
					default:
					}
					i := i
					eg.Go(func() error {
						chunkData := make([]byte, chunkSize)
						n, err := joinReader.ReadAt(chunkData, int64(i*chunkSize))
						if err != nil {
							return err
						}
						select {
						case <-ectx.Done():
							return ectx.Err()
						default:
						}
						expectedChunkData := dataChunks[i].Data()[swarm.SpanSize:]
						if !bytes.Equal(expectedChunkData, chunkData[:n]) {
							return fmt.Errorf("data mismatch on chunk position %d", i)
						}
						return nil
					})
				}
				err = eg.Wait()

				if !errors.Is(err, expErr) {
					t.Fatalf("unexpected error reading chunkdata at chunk position %d: expected %v. got %v", i, expErr, err)
				}
			}
			t.Run("no recovery possible with no chunk stored", func(t *testing.T) {
				readCheck(t, storage.ErrNotFound)
			})

			if err := putter.store(shardCnt - 1); err != nil {
				t.Fatal(err)
			}
			t.Run("no recovery possible with 1 short of shardCnt chunks stored", func(t *testing.T) {
				readCheck(t, storage.ErrNotFound)
			})

			if err := putter.store(1); err != nil {
				t.Fatal(err)
			}
			t.Run("recovery given shardCnt chunks stored", func(t *testing.T) {
				readCheck(t, nil)
			})

			if err := putter.store(shardCnt + parityCnt); err != nil {
				t.Fatal(err)
			}
			t.Run("success given shardCnt data chunks stored, no need for recovery", func(t *testing.T) {
				readCheck(t, nil)
			})
			// success after rootChunk deleted using replicas given shardCnt data chunks stored, no need for recovery
			if err := store.Delete(ctx, swarm.NewAddress(swarmAddr.Bytes()[:swarm.HashSize])); err != nil {
				t.Fatal(err)
			}
			t.Run("recover from replica if root deleted", func(t *testing.T) {
				readCheck(t, nil)
			})
		})
	}
}

// TestJoinerRedundancyMultilevel tests the joiner with all combinations of
// redundancy level, encryption and size (levels, i.e., the	height of the swarm hash tree).
//
// The test cases have the following structure:
//
//  1. upload a file with a given redundancy level and encryption
//
//  2. [positive test] download the file by the reference returned by the upload API response
//     This uses range queries to target specific (number of) chunks of the file structure
//     During path traversal in the swarm hash tree, the underlying mocksore (forgetting)
//     is in 'recording' mode, flagging all the retrieved chunks as chunks to forget.
//     This is to simulate the scenario where some of the chunks are not available/lost
//
//  3. [negative test] attempt at downloading the file using once again the same root hash
//     and a no-redundancy strategy to find the file inaccessible after forgetting.
//     3a. [negative test] download file using NONE without fallback and fail
//     3b. [negative test] download file using DATA without fallback and fail
//
//  4. [positive test] download file using DATA with fallback to allow for
//     reconstruction via erasure coding and succeed.
//
//  5. [positive test] after recovery chunks are saved, so forgetting no longer
//     repeat  3a/3b but this time succeed
//
// nolint:thelper
func TestJoinerRedundancyMultilevel(t *testing.T) {
	r2level := []int{2, 1, 2, 3, 2}
	encryptChunk := []bool{false, false, true, true, true}

	for _, rLevel := range []redundancy.Level{0, 1, 2, 3, 4} {
		for _, encrypt := range []bool{false, true} {
			for _, levels := range []int{1, 2, 3} {
				// Skip tests that don't meet the filter criteria to save time
				if r2level[rLevel] != levels || encrypt != encryptChunk[rLevel] {
					t.Skip("skipping to save time")
					continue
				}

				// Calculate chunk count
				shardCnt := rLevel.GetMaxShards()
				if encrypt {
					shardCnt = rLevel.GetMaxEncShards()
				}

				var chunkCnt int
				switch levels {
				case 1:
					chunkCnt = 2
				case 2:
					chunkCnt = shardCnt + 1
				case 3:
					chunkCnt = shardCnt*shardCnt + 1
				}

				testName := fmt.Sprintf("rLevel=%v_encrypt=%v_levels=%d_chunks=%d_incomplete", rLevel, encrypt, levels, chunkCnt)
				t.Run(testName, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						runRedundancyTest(t, rLevel, encrypt, chunkCnt)
					})
				})

				// For the "full" test cases
				switch levels {
				case 1:
					chunkCnt = shardCnt
				case 2:
					chunkCnt = shardCnt * shardCnt
				case 3:
					continue
				}

				testName = fmt.Sprintf("rLevel=%v_encrypt=%v_levels=%d_chunks=%d_full", rLevel, encrypt, levels, chunkCnt)
				t.Run(testName, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						runRedundancyTest(t, rLevel, encrypt, chunkCnt)
					})
				})
			}
		}
	}
}

// Helper function to run the redundancy test without nested t.Run calls
func runRedundancyTest(t *testing.T, rLevel redundancy.Level, encrypt bool, size int) {
	t.Helper()

	store := mockstorer.NewForgettingStore(newChunkStore())
	seed, err := pseudorand.NewSeed()
	if err != nil {
		t.Fatal(err)
	}
	dataReader := pseudorand.NewReader(seed, size*swarm.ChunkSize)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pipe := builder.NewPipelineBuilder(ctx, store, encrypt, rLevel)
	addr, err := builder.FeedPipeline(ctx, pipe, dataReader)
	if err != nil {
		t.Fatal(err)
	}
	expRead := swarm.ChunkSize
	buf := make([]byte, expRead)
	offset := mrand.Intn(size) * expRead

	// Helper function to test reading with different strategies
	canReadRange := func(s getter.Strategy, fallback bool, canRead bool, description string) {
		t.Logf("Testing: %s", description)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		decodingTimeoutStr := time.Second.String()

		ctx, err := getter.SetConfigInContext(ctx, &s, &fallback, &decodingTimeoutStr, log.Noop)
		if err != nil {
			t.Fatal(err)
		}

		j, _, err := joiner.New(ctx, store, store, addr, redundancy.DefaultDownloadLevel)
		if err != nil {
			t.Fatal(err)
		}
		n, err := j.ReadAt(buf, int64(offset))
		if !canRead {
			if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected error %v or %v. got %v", storage.ErrNotFound, context.DeadlineExceeded, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if n != expRead {
			t.Errorf("read %d bytes out of %d", n, expRead)
		}
		if _, err = dataReader.Seek(int64(offset), io.SeekStart); err != nil {
			t.Fatal(err)
		}
		ok, err := dataReader.Match(bytes.NewBuffer(buf), expRead)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Error("content mismatch")
		}
	}

	// First sanity check and recover a range
	store.Record()
	canReadRange(getter.NONE, false, true, "NONE w/o fallback CAN retrieve")
	store.Unrecord()

	// Do not forget the root chunk
	store.Unmiss(swarm.NewAddress(addr.Bytes()[:swarm.HashSize]))

	// After we forget the chunks on the way to the range, we should not be able to retrieve
	canReadRange(getter.NONE, false, false, "NONE w/o fallback CANNOT retrieve")

	// We lost a data chunk, we cannot recover using DATA only strategy with no fallback
	canReadRange(getter.DATA, false, false, "DATA w/o fallback CANNOT retrieve")

	if rLevel == 0 {
		// Allowing fallback mode will not help if no redundancy used for upload
		canReadRange(getter.DATA, true, false, "DATA w fallback CANNOT retrieve")
		return
	}

	// Allowing fallback mode will make the range retrievable using erasure decoding
	canReadRange(getter.DATA, true, true, "DATA w fallback CAN retrieve")

	// After the reconstructed data is stored, we can retrieve the range using DATA only mode
	canReadRange(getter.NONE, false, true, "after recovery, NONE w/o fallback CAN retrieve")
}

type chunkStore struct {
	mu     sync.Mutex
	chunks map[string]swarm.Chunk
}

func newChunkStore() *chunkStore {
	return &chunkStore{
		chunks: make(map[string]swarm.Chunk),
	}
}

func (c *chunkStore) Get(_ context.Context, addr swarm.Address) (swarm.Chunk, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	chunk, ok := c.chunks[addr.ByteString()]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return chunk, nil
}

func (c *chunkStore) Put(_ context.Context, ch swarm.Chunk) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chunks[ch.Address().ByteString()] = swarm.NewChunk(ch.Address(), ch.Data()).WithStamp(ch.Stamp())
	return nil
}

func (c *chunkStore) Replace(_ context.Context, ch swarm.Chunk, emplace bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.chunks[ch.Address().ByteString()] = swarm.NewChunk(ch.Address(), ch.Data()).WithStamp(ch.Stamp())
	return nil
}

func (c *chunkStore) Has(_ context.Context, addr swarm.Address) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, exists := c.chunks[addr.ByteString()]

	return exists, nil
}

func (c *chunkStore) Delete(_ context.Context, addr swarm.Address) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.chunks, addr.ByteString())
	return nil
}

func (c *chunkStore) Iterate(_ context.Context, fn storage.IterateChunkFn) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, c := range c.chunks {
		stop, err := fn(c)
		if err != nil {
			return err
		}
		if stop {
			return nil
		}
	}

	return nil
}

func (c *chunkStore) Close() error {
	return nil
}

func TestJoinerCrashTest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := inmemchunkstore.New()

		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		type cc struct {
			a string
			d string
		}
		for _, ch := range []cc{
			{a: c1addr, d: c1},
			{a: c2addr, d: c2},
			{a: c3addr, d: c3},
			{a: c4addr, d: c4},
			{a: c5addr, d: c5},
			{a: c6addr, d: c6},
		} {
			ca, _ := hex.DecodeString(ch.a)
			cdata, _ := base64.StdEncoding.DecodeString(ch.d)
			cch := swarm.NewChunk(swarm.NewAddress(ca), cdata)
			fmt.Printf("addr %s,datalen %d\n", ch.a, len(cdata))
			err := store.Put(ctx, cch)
			if err != nil {
				t.Fatal(err)
			}

		}

		// cdata, _ := base64.StdEncoding.DecodeString(c6)
		// size := binary.LittleEndian.Uint64(cdata[:swarm.SpanSize])
		// panic(size)
		addrToFetch := swarm.MustParseHexAddress("95378adf59567d5db28e970fc60d2dcf0568f11804fd8aa27d2ee7c9eac24100")
		j, _, err := joiner.New(ctx, store, store, addrToFetch, redundancy.DefaultDownloadLevel)
		if err != nil {
			t.Fatal(err)
		}

		b := make([]byte, swarm.ChunkSize)
		for range swarm.Branches {
			_, _ = j.Read(b)
			//if err != nil {
			//t.Fatal(err)
			//}
			//if c != swarm.ChunkSize {
			//t.Fatalf("chunk %d expected read %d bytes; got %d", i, swarm.ChunkSize, c)
			//}
		}

		for _, ch := range []cc{
			{a: c1addr, d: c1},
			{a: c2addr, d: c2},
			{a: c3addr, d: c3},
			{a: c4addr, d: c4},
			{a: c5addr, d: c5},
			{a: c6addr, d: c6},
		} {
			ca := swarm.MustParseHexAddress(ch.a)
			fmt.Println(ch.a)
			j, _, err := joiner.New(ctx, store, store, ca, redundancy.DefaultDownloadLevel)
			if err != nil {
				t.Fatal(err)
			}
			b := make([]byte, swarm.ChunkSize)
			for range swarm.Branches {
				_, _ = j.Read(b)
				//if err != nil {
				//t.Fatal(err)
				//}
				//if c != swarm.ChunkSize {
				//t.Fatalf("chunk %d expected read %d bytes; got %d", i, swarm.ChunkSize, c)
				//}
			}

		}
		//c, err := j.Read(b)
		//if err != nil {
		//t.Fatal(err)
		//}
		//if c != 42 {
		//t.Fatalf("last chunk expected read %d bytes; got %d", 42, c)
		//}
	})
}

const (
	c1addr = "324881a5e0980e21eec6ab4348767a322260b4d477198aeb2500d9d492a99518"
	c2addr = "7c512937c1aac8d772cff0d071cbdcda15748c9d422904007342a30dd58ef05d"
	c1     = `ABAAAAAAAABSSUZGdl0kAFdFQlBWUDggal0kAPBCdp0BKtALwA8+USKORSOiISKnkT2gcAoJZ2i1
M9COZP8DLj8pft/2X+bfkj+9/Z/Tv6V/zv3M/5/u4/qf+z6+XeU9P/7PDJ8l//D1tfrH/m9l/zxv
4Pi1/5PPW/8vO5+t/+f05XEVD21+Dz7B/c+KCavyf7f5v/8f/4/9Nsn+bf3n/r/4rnWcm/q/+e/u
P7sf5D1V/cP9R/afIU8z/uP+8/wP+B+QH+R/0j/Qf2P/Lf9H/J/Kr/Ef9n/Y/5TxUOvf3//qf4r/
N/uZ9gP84/tP/I/vn5N/Jj+D/8P+U9Tf6j/gf+z/ofzD+wD+bf2z/g/472z/5L9rfYC/VP8b/6v8
p8AH80/s3+//uv+i97f9d/7/9n/tv3E9l/6p/nv/Z/pv+F+4P0F/oP99/8P+X/1/vk+zf+4v7zfC
r0elK/yP///y7q+T+fr/vf9D2Tua/fL9v+y/cHyMf8vLH6r/2ehp71/g/+n/X/mD8lP/j//PdJ/Q
/+j/8vz7/5v0k/5v/yf6v/X/CL/2/u/8Zf6t/7vRm/6H7de5B/4P3K/8Xuh/8r9s/938uX9R/4X/
/9sb/xf//35v67/2f//72f9L/8PrO/+z98fja/rv/f/dD4mf3Q//+pdfJf+R5P/mP8r/1v9B+6nm
H+PfPf6z+3/5j9nP3k+wf8S/9f9r+/3/G8mPqH9P/9v9v/xP3D+Af5p+UvSv+v//H+89u//N/nf9
j//P+T6F/lv7R/4f8l/r/3B+Qj8n/qP/K/wX+h/aj4Q/wP28/5Hfda//sf/v/uf+H+7vyF+7v4P9
pf9v7Bn7XnP+1/9T/9f8r/l/Ij/Y/9p/9f9z/vvjD/qfuV+//rD/5f+l+6PwLf6H/Yft7/yPhW/1
Pry+Kv5v/wv3F/Oj7K/6B/nv2q9vX//+9v9pP///0PiVSCJIbnovHL95L1rarDUST8h3PDlYjMEm
Gt+0L9P60UL4b8pT3ZtdxbPiLQb7mCOpw6f/Ci2pNcKzI4OhWt75NHGND2gn5Om2cK8ZAenvEr2S
TfFBRwMhRtDM9RXUl5vrae9RptdayKzDlWPTDd9xjzJD7uoB/J6oK6momRK+VTvqer76W4Yc8arp
ExDucueI+sTlav2ka3kmEVAdxT3kluOCSniKEouTuAFz8mM4u/D3YG0avl6SeEd5np2aMdNMI8aq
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`

	c2 = `AAAIAAAAAIIySIGl4JgOIe7Gq0NIdnoyImC01HcZiuslANnUkqmVGIRsjxeUGAQ9EQAAkG1lCMb3
xV8CZDRjDgmVZXh6Hjlko1p+oZQje5SFCgvYvracF5Jow8HsPm8OApY5J2XHyT86MmcRc9ds+zQP
NWAuwXEkIPJnl08xLVT4/wIGLPCmny++pkHEUxr1H5NTRsOhdDnNQYzbXKX91PF+Y/s7uOgtO0rw
cDmL7vXmFi6ZzxQLriRMHgWhsTNEw6cxKi6CbMmfTIvip9O9ABjCkdtRRRHhMOzFsMtcIK32PIXt
x3WstwQgf9WvpkPqACL40lFgPW5NVFkvfV/7ldzbVRM/dSyP9UxSgb440lBPG2BvSjFyVyLPfzJj
hFlNF4MXseDih83y4Sl2KrMB8DIYMakt+P0u05S9hjkp1oZ0QovRJ4ZOcz+KXN+/WUrBbql8ovs+
NzZ8WufOsjmMV1jP3TG5PNsTZJKH+OLVZ6rCA6c9IYuEJV+U5mlOd6ILys5TTZ1yt1P6M8ITFIFq
2tQSIPvCbAsDc3FFVzIgbUelPoT9L5C2FsHMShDUAoCNIDSOThcnwPTCph8kJN6y3qtuJomj0Uoo
b9sD46C2prwcz7KPfCHztObwwHeSteHS3G65plU7yL5YvDorEGKDO7kWPuC9MujVxkMvXW95ceBy
p6QnDB85+O5i+TT1UD0cKpF0vqR+qlbvNpTl67g66+jmiREqU2uBlld4dAujjaCR6cKnEccFMLmj
GTvn+EyF+ls1FguVODq8I6bMV5c/23i3Fpbwwyye2wgRLWjUX/Ny/EosOi9nv/vp02N1bPi8Vmbk
7wNYmexu43CX7lEYzcM2c4R8LzAd8vkPiJBFI2vCnZKN2RXh/l8W+IpgCdomSdp5xapYWEkyHkHl
5Fj7gH0rLYESVOhtQE996Ncl1OVWtlYGnfzPWIL1CrgrjH97DVXrf9NBqCjc5SEUO2GKKYUU9DTv
xbw49w7prbtBb2YwJ/GbOD0KZ2wSDp+5XJqtDoKDTi/FEMbYT6agvnFpc8k43Tfb0gD7jeI05BIe
dvQfVOOQwwldSw2iNSz0RtTNimvYrk504mdnCjsvlLg9XwwIiknickGlCG8aqgU/8soCcgQ2HyPV
nrhl6HC6zQhulsslSJlQZ+mh9//nUulPpMBzIt6MUQf45ZeJvOIJ8/NwYHiAbwV79PQ37o1UOekE
uVG884c3N1hC0SX3N7UwpUrBr54G9+Sdfko36nURJO0bM0w45hcFeO8UvmePLBeiqFxwgSqbCUQH
dxL95CpJUWMYPthl0xt8XyooOpf7tktuyovGdSOvMMAZ8D2U09iR9TA5hOSWGNI77o4YhBe1TeEK
GNG6uYwR+sWfrqW9e0hLwl2Jz6bMvFem5F+gEIgLiplOb9vfSIjZ5foOOqqTp10g4mNSUiCztnf9
hMmDIMhLfg1th8MQoEh9Mx83xRuU/Ie/XUfHlDRQ6uMwktnvLFiLa+DsJg8G2DV/GPOF777pn8AV
17TVrnWTwetw793qfQpWtMLkJJgC9PZb6c/iFpYc3a+M35vXB5NOlfAs2Gre7d0jsmkpMC8iENYx
bX4KVEc+383kxiSs7D50eiaRCsf5gt/EY0efwgei5k5BZXEQH+QZDwJtsmXx2/zpTsoteJ0zweGX
qepH5ZnXn8qAms68TTnXdOFZp/okkcr+geZ3TcsrjMUi7yAfkbls405oYWNiIFNRWzgASVYstHsV
QE8n9r7oe92j/hoOgZNLAJk50DCb+dblKhl8Unwz2lGWMHGgmpXk4bw04KTc9mLR2VasqOis55qr
UeDcny1TAjOvk3LbIZcyLRmT2U2qR8qCRGwy05lGyMK5fXUT6lN9ddLGar7j/kbLjwevDkzeFnu0
g6+9Cer1xVsYNvxZmt5WiKQfbk3Poq6WwTJss50qicMZvag23GtOeTV2vvKM1EWx0m3VhsuBHJfa
Iw7og7W4pm5PnrVs2eu81tbJt2YRKuXD6Li3wjJb007GT8lJZTIiZhGy4y1ie3yluft83iwsu+U9
+0Xj/dcUdkGVmZx3A6BfjtbLFV4CJ/574sYTDbAZyQ0ajGOeK5hQh5avD+c4i47W1EjSONpgufBS
e6O2Vi17CM0YyA7wgwftjXuW8WiuoC6XWZjx1FbOOniD3Nv7GgJza0AFG8yi/8vosICZjs5iA3tO
cWMLCoZ+DHR93He3zwzWeOu3kTfRSpeHgP7iw1BTnPHWTTq/zVfJeCw151fdh4LnRf/uKksvZ863
TNthpxPFFE7Q5DZ/hF553yl4p8NqAWZl6WO2ZQ+r+pKyfjLGqifqvnApe7BAU1Hwd/KcWfL41eBh
4jr9GAtDSHgYjKF1wycNXUrhJFOOTGg123qj2g2nD3MblyLPbsQL1gRVmNxjBbZfJvzlU+qn2IEt
l7wGFp5rmB84iR/n8P5IfOltlgNgQ/5msF4BHy7zR2LtRwNcJyt1keyoawuX58QFlKE5PKcK1o9G
DDSmeTTAjwSS/6KBqrpOASaK6W8Y9QvFdC+tans4ZdThIvUvt9O9OhsRRR24PyW2RA4Qws08iUW3
xDh79FET0P/7R6XZU49SQqfZCUvl3lZ4PYcteoQYVR5xMNTKrUtqKeCPqDHNy4Ud3U30spJkrBro
HRexxe07MC01fVM+dt1bN1m2UMdv+YtI7qi4xctuc8ny/fcNQzAzJvifIZA+/kf1XZnRBDWHhdnb
tCKEZSWp8aodoDIsVDBaQJmQI6q7yn37NZTP18Ipf2IFC3t/IziSulPOSqxnPahSQOyNdtyKbcsi
NAZCkQ3XYTI1gzsZgGXQ2kl4RT7MdKGvgGoNUowIOX5c6zLwOaGl8ABlUpH50h/IRbgVurppaPha
NX/fEGb057iloTPhgTpT02EvJV9ePNrB/8DGgzoX18LrjXklEnJrvcx6kYoJd4MpUPUF9OTOFnzq
+hZMoweMHiEhAqvJs34pFehgPhyQnWMKCLKGjQBGoJuTRP9uUBE/3jKV1VjlmplzTmClLuOFBuTT
uHUb3Eg+9gySR+iAdY+apej3jsr6tItR8ePMZlWatABMkO1mjrxDdqS8lG+ywFaffWNUbjXFFaFJ
RPQZyHtQcGD0+JjYFhvJqYQHlMQY2KCrLrF6DgXQXqyQEZQVgKBFamlttVVZlLsX/XfPqbRRYr01
LO7Fk7Um1fHvo4YXXh1G+l4A3NNG832C8vj9Ma31qNV/U9QoWGUKs3csCo9QSPQsqc3HE0IOXM2H
Vuk9g1azgiERlRR5qN2KG5C1T4bbJwoX6xNXMqUqGfFql9/AWHHGIKW+CURx5a1NmVsNNzx0toXP
EH6TSq2ovJ39ZwMCirR3k15MiW1mdy3aiw/SJD0uAVLVQW+0ksqHp6/91/Hmm92CwUU3wQvFSoh7
UcGLG3pFjjUjkrQAhrQzWkn3AygYgDBKBII7xkcLRyT+hxV/0P5iY72NhqLPv1Mt+kh3HGGoZK3M
LNOMcimcl5DsgI1zcb51Eji6T5aNCucHAd5FUIhjX1MAflSJvZJ35zCARf59gqn88I+/Hy4upDZb
1ReDqzBAR5JyNZhgwyRaRCIVyzP9MlOllCFYY0EKiiH9Y85FEVWfAtO8dHiMYp42G1EyLEIMZYXc
RYfznrSj5UcfQGThgVHqCl5pjOOfjASc2HeWzew2Pm0eR0m3xs68zsSMLoD2wu9x6pOoPHJAurx/
FdL6q3MVzGHHs8LyM4af34J20RoRc8XsnPgSaAuJ1yNQsEXGL6d18gpFSWuI2n1PU8S950SG/NG4
SLVurF9ghwjtt76Yu/pzXk/+rVVmiC146KwCjcUeHnq438MnPQGqy6UOY2l/A6f03BptMmTGDaqO
GqQE9kfxTJ1j7P7QbSxefB3/NEcfqlv0h7wA9rfN2JDkWAbVW6KTtQ3G3KL+931TFkvGcmsL1yY2
8XDhdKvuLiwYBkODJ9gas6a8GkC3Fxr+mqEd98dl9IdRO6aky6jg8exB4mbCvuRd/wYef/e2vC1s
hihPOCponPbQTufNLTZowinU83fZj/XcleillPRNWOSU7PxulfBX5bh3lNs+6cSG+AXlixSoHJiA
szPRK5xsRAXC/HGVYDOjlAQezTNx9dGRHW23kg8XX0sYTq9/OBtDRe9YLS0M9uURogFKBGAJJP7c
laEO+l9Yvac1O2MsIPVSQHQBcsaefo+ZbGt8apigu7EZgoWijFyGSM028j1yvb2p7Z09sZL8D9mZ
PVmzthMymx8jTPyPHe5j/oFPx7pZLGJzhBGqp+fTsUa8f8NdaZlMmHzfIqhDwmcmb8tnH9BiWJ/B
XEqUEux6gjbuCWEeQfA2wOr88qOttX8Uq2mamxtM0U1vVVbwiGJ8i4J0ALsodPpiUle8979fp4uz
iu5VO24YGzPfb6NegHKmxJoj4A2YFiepZ1XYcHKV0yBtRAXvXzwipDudcAYE3cvh+I+E23oQ6TI7
9M+O6KkurjLVUtVYLat+kduRkGLjjSz5JOvU2fAs2xDC1+0YW0fD7ODez920LiZr6/q+yMfzGkdH
MsW4DVZF2bYwoNbKj0sM/WYr7jEQfNQ95bDDLaamPR8f72BXQhiRLILd/xY/MUdQE3vB4G4tIzJA
d649IPyGA/C6PtsqqYqP3NJlRPKDeLAq+3tHJe7qKwVtwoFwFY/11s3JAc/IZ2B5vdmTij7IZxOY
+nSYDUEeOvXYtVmg6drS6+wrIAcvllYtek5VcPlvjsdiYQoSZ/a4teiCZfqj8H+uqm5aTSH6doRF
4gcIpI7FChpw0fANjyWc3VMrq2SjQmshp0vATQ3dRxKuyi/eqluPUhNtpZ6kL/+qNw4gN7Ovvw6h
CgXVcIxAK+hOkgzZ15wnla3QVndSgSjXSLCxrLC6Y61K3YjAfY6yMDWHTDYMRl0p/dDaAuvi7JvF
O7aHuMcoaE9rs9TsPmYuCPEWkQWjltVWCW7192Dwly6m8zl0x4R47VdT0rJUzIjcmvd+CH9UsrMH
2cf/d49uEsOuXdd7ZI3q7zlBZ+gw5DW5rmhCJNBCjvBEnxAuyPudiYvNDZ7lrccr73X614B5f9kK
AEaaADJG9YwRFCtWs3ECi5TQ4Gr2In2tIsyKwW8PLjjlXv64SssTebxIdMdV8NyAJClYbDCTKOgf
0UXB590QpASty/Ll6+kzkesmh4+nSon0hQRUImIN9eOQfgmcg6MsGVqfoxmkKnk16rYQjYVBs1yV
mIBmN0om3BHwfF6shi5mMMGFx4fbSbslcWmHtD4rIxm4H6OVXL2HJ+c14Ybjz9HYOkcEomL7FVY8
Fa2ACytgrBkylA9JD24tDi59OwVtdHi7MAVMY4uVbTl4uqPN6a1NmWyU2SxO9LA507Ty6ZgYk7RG
HQ+pCZ/Hil0B48juChKuuib1WJu52HmAEZOuZ8yuCrDycJCyrFJ3tF4VlaFOxH7zmvFaQSTzTZsM`

	c3addr = "147a4a13002cfe9033b04bbf64b4de8091645930fa58f170fa146b0a7e0d7695"
	c3     = `gAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAFdos7an21bSHRq/9A1Bzr/I
NEj+2NfpsG7A07Bz8o8gZlBQd3alRIQsYy7R3ekvikVqiElTCDSfFHRy3jwWIPgAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA`

	c4addr = "6650507776a544842c632ed1dde92f8a456a88495308349f147472de3c1620f8"
	c4     = `fl0kAAAAAIJ8USk3warI13LP8NBxy9zaFXSMnUIpBABzQqMN1Y7wXRPFw0PNAg6vRVg5L/5pjaal
If2+1wD3yeVMwMfBPSTqXW26uKeiuaZYVb/OsbxnWHm+MSxucOV3EMYfvFzUPPeYAWuS3Q9Y/41o
E5JlxAXLi2oM96sHxhqwg4+tQDdvq67lFoIc3dphB6d6FK9rZl4KJpgN3WAcxbxwbRmsDmmA/+IY
B9LqpcgyrxA8jRQX3FB2LoaXKZSZdq3CC3V3gdTp3xFNRgmjGJDxHmM+uMtUCKfjOJEGBKoY+ewI
GEGDY6aHga6ZM5f0Xy0hyYAp+sSljMaLb4FepkxEEoC/UdYitmPVJ2ov76eB3B94UiZ4dGZuSfvZ
47+mhUDZfZBWJmOBJT0pGjYd5oXXAfxV17SDCqQKAeFwS44gJaxqUGn3otwIX95zfDSH5+3m/PnY
sFDSGN05WXflmIun3nt9eqIRAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA`
	c5addr = "8504f2a107ca940beafc4ce2f6c9a9f0968c62a5b5893ff0e4e1e2983048d276"
	c5     = `gAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAFdos7an21bSHRq/9A1Bzr/I
NEj+2NfpsG7A07Bz8o8gAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA`
	c6addr = "95378adf59567d5db28e970fc60d2dcf0568f11804fd8aa27d2ee7c9eac24100"
	c6     = `YAEAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAFdos7an21bSHRq/9A1Bzr/I
NEj+2NfpsG7A07Bz8o8gAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAIAQAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAABIBLwAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAhQTy
oQfKlAvq/Ezi9smp8JaMYqW1iT/w5OHimDBI0nYAPnsid2Vic2l0ZS1pbmRleC1kb2N1bWVudCI6
IjQ0d2V5ZmRsNnI5aDEud2VicCJ9CgoKCgoKCgoKCgoKCgoKEhI0NHdleWZkbDZyOWgxLndlYnAA
AAAAAAAAAAAAAAAUekoTACz+kDOwS79ktN6AkWRZMPpY8XD6FGsKfg12lQAeeyJDb250ZW50LVR5
cGUiOiJpbWFnZS93ZWJwIn0KAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA`
)

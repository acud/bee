// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package joiner_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"io"
	"testing"
	"time"

	"github.com/ethersphere/bee/v2/pkg/file/joiner"
	"github.com/ethersphere/bee/v2/pkg/file/redundancy"
	"github.com/ethersphere/bee/v2/pkg/storage/inmemchunkstore"
	"github.com/ethersphere/bee/v2/pkg/swarm"
	"github.com/ethersphere/langos"
)

// smallFileBufferSize mirrors the lookahead buffer size that pkg/api uses when
// serving sub-10MB files through langos (see lookaheadBufferSize in bzz.go).
// langos peeks one buffer ahead, i.e. while serving from offset 0 it also issues
// a ReadAt at this offset.
const smallFileBufferSize = 8 * 32 * 1024 // 262144

// TestJoinerLangosCrash reproduces the joiner panic exercised by
// TestJoinerCrashTest, but against the actual malformed sub-reference of the
// tree, read the way the /bzz file-serving path reads it (through langos
// look-ahead) rather than by sequentially reading the root.
//
// c6addr is the tree root. TestJoinerCrashTest joins c6addr directly, but the
// root advertises a span (352) smaller than its own chunk data, so the joiner
// treats it as a single leaf, copies 352 bytes and stops without ever
// descending into the tree - hence no panic there.
//
// The /bzz endpoint instead resolves c6addr as a manifest and ends up serving
// the child reference c2addr, whose header advertises a span (524288 bytes) far
// larger than the data actually present in the tree. Serving it wraps the joiner
// in langos, which reads from offset 0 while peeking the next buffer at offset
// smallFileBufferSize. That peek's ReadAt descends into a 4096-byte leaf with an
// offset past its end and panics with "slice bounds out of range", crashing the
// node.
func TestJoinerLangosCrash(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	store := inmemchunkstore.New()
	for _, ch := range []struct{ addr, data string }{
		{c1addr, c1},
		{c2addr, c2},
		{c3addr, c3},
		{c4addr, c4},
		{c5addr, c5},
		{c6addr, c6},
	} {
		addr, err := hex.DecodeString(ch.addr)
		if err != nil {
			t.Fatal(err)
		}
		data, err := base64.StdEncoding.DecodeString(ch.data)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Put(ctx, swarm.NewChunk(swarm.NewAddress(addr), data)); err != nil {
			t.Fatal(err)
		}
	}

	// Join the malformed child reference directly, as /bzz does after resolving
	// the manifest at c6addr.
	ref := swarm.MustParseHexAddress(c2addr)
	reader, _, err := joiner.New(ctx, store, store, ref, redundancy.DefaultDownloadLevel)
	if err != nil {
		t.Fatal(err)
	}

	// Serve it exactly like the API does: wrap the joiner in langos and read it
	// from the start. langos' look-ahead peek issues the panicking ReadAt at
	// offset smallFileBufferSize. Once the joiner rejects such malformed trees
	// this should instead return an error here.
	lr := langos.NewBufferedLangos(reader, smallFileBufferSize)
	if _, err := io.Copy(io.Discard, lr); err != nil {
		t.Fatalf("read through langos: %v", err)
	}
}

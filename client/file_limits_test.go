// SPDX-License-Identifier: MIT

package client

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/service"
)

func TestReadFileStreamMaxTotal(t *testing.T) {
	env := newVirtualPair(t)
	ctx := t.Context()
	file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
	go serveComplexACK(ctx, env.PeerTr, env.Local, func(choice uint8) ([]byte, error) {
		return service.EncodeAtomicReadFileACK(service.AtomicReadFileACK{
			EndOfFile: false, Access: service.FileAccessStream, Data: []byte("abcdefgh"),
		})
	})
	_, err := env.Client.ReadFileStream(ctx, env.Target, file, FileReadOptions{ChunkSize: 8, MaxTotal: 8})
	if !errors.Is(err, bacnet.ErrLimitExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestReadFileRecordsMaxTotal(t *testing.T) {
	env := newVirtualPair(t)
	ctx := t.Context()
	file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
	go serveComplexACK(ctx, env.PeerTr, env.Local, func(choice uint8) ([]byte, error) {
		return service.EncodeAtomicReadFileACK(service.AtomicReadFileACK{
			EndOfFile: false, Access: service.FileAccessRecord,
			Records: [][]byte{[]byte("r")}, RecordCount: 1, StartPosition: 0,
		})
	})
	_, err := env.Client.ReadFileRecords(ctx, env.Target, file, 0, FileReadOptions{ChunkSize: 1, MaxTotal: 1})
	if !errors.Is(err, bacnet.ErrLimitExceeded) {
		t.Fatalf("got %v", err)
	}
}

// A device that answers with more than it was asked for does not make the
// result longer than MaxTotal, also in the answer that ends the file; a file
// of exactly MaxTotal is read whole.
func TestReadFileOverMaxTotal(t *testing.T) {
	file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
	for _, tc := range []struct {
		size    int
		limited bool
	}{{8, false}, {9, true}} {
		for _, eof := range []bool{true, false} {
			if !tc.limited && !eof {
				continue
			}
			t.Run(fmt.Sprintf("%d of 8, end %v", tc.size, eof), func(t *testing.T) {
				check := func(what string, n int, err error) {
					t.Helper()
					if n != 8 || tc.limited != errors.Is(err, bacnet.ErrLimitExceeded) || !tc.limited && err != nil {
						t.Errorf("%s: %d read, %v", what, n, err)
					}
				}
				env := newVirtualPair(t)
				go serveComplexACK(t.Context(), env.PeerTr, env.Local, func(uint8) ([]byte, error) {
					return service.EncodeAtomicReadFileACK(service.AtomicReadFileACK{
						EndOfFile: eof, Access: service.FileAccessStream, Data: make([]byte, tc.size),
					})
				})
				data, err := env.Client.ReadFileStream(t.Context(), env.Target, file, FileReadOptions{MaxTotal: 8})
				check("stream", len(data), err)

				env = newVirtualPair(t)
				go serveComplexACK(t.Context(), env.PeerTr, env.Local, func(uint8) ([]byte, error) {
					records := make([][]byte, tc.size)
					for i := range records {
						records[i] = []byte("r")
					}
					return service.EncodeAtomicReadFileACK(service.AtomicReadFileACK{
						EndOfFile: eof, Access: service.FileAccessRecord, Records: records, RecordCount: uint32(tc.size),
					})
				})
				recs, err := env.Client.ReadFileRecords(t.Context(), env.Target, file, 0, FileReadOptions{MaxTotal: 8})
				check("records", len(recs), err)
			})
		}
	}
}

func TestReadFileAccessMismatch(t *testing.T) {
	env := newVirtualPair(t)
	ctx := t.Context()
	file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
	go serveComplexACK(ctx, env.PeerTr, env.Local, func(choice uint8) ([]byte, error) {
		return service.EncodeAtomicReadFileACK(service.AtomicReadFileACK{
			EndOfFile: true, Access: service.FileAccessRecord, Records: [][]byte{[]byte("x")}, RecordCount: 1,
		})
	})
	_, err := env.Client.ReadFileStream(ctx, env.Target, file, FileReadOptions{})
	if !errors.Is(err, bacnet.ErrProtocolViolation) {
		t.Fatalf("got %v", err)
	}

	env2 := newVirtualPair(t)
	ctx2 := t.Context()
	go serveComplexACK(ctx2, env2.PeerTr, env2.Local, func(choice uint8) ([]byte, error) {
		return service.EncodeAtomicReadFileACK(service.AtomicReadFileACK{
			EndOfFile: true, Access: service.FileAccessStream, Data: []byte("x"),
		})
	})
	_, err = env2.Client.ReadFileRecords(ctx2, env2.Target, file, 0, FileReadOptions{})
	if !errors.Is(err, bacnet.ErrProtocolViolation) {
		t.Fatalf("records mismatch: %v", err)
	}
	_ = apdu.ServiceAtomicReadFile
}

func TestFileHelperRequestErrors(t *testing.T) {
	env := newVirtualPair(t)
	_ = env.Client.Close()
	file := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeFile, Instance: 1}
	if _, err := env.Client.ReadFileStream(context.Background(), env.Target, file, FileReadOptions{}); err == nil {
		t.Fatal("stream closed")
	}
	if _, err := env.Client.ReadFileRecords(context.Background(), env.Target, file, 0, FileReadOptions{}); err == nil {
		t.Fatal("records closed")
	}
	if _, err := env.Client.WriteFileStream(context.Background(), env.Target, file, 0, []byte("x"), FileWriteOptions{}); err == nil {
		t.Fatal("write closed")
	}
}

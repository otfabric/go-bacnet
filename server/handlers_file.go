// SPDX-License-Identifier: MIT

package server

import (
	"context"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// fileFor finds the File object of an AtomicReadFile or AtomicWriteFile
// and checks the access method, with bacnet-stack's error choices
// (h_arf.c, h_awf.c): an object that is not a File is
// inconsistent-object-type, a method the file does not use is
// invalid-file-access-method.
func (s *Server) fileFor(ctx context.Context, id bacnet.ObjectIdentifier, access service.FileAccessMethod) (object.FileAccessor, error) {
	o, ok := s.dev.Object(id)
	if !ok {
		return nil, object.ErrUnknownObject
	}
	f, ok := o.(object.FileAccessor)
	if !ok || id.Type != bacnet.ObjectTypeFile {
		return nil, object.ErrInconsistentObjectType
	}
	stream, err := callObject(ctx, s, !libraryObject(o), id, func(context.Context) (bool, error) { return f.StreamAccess(), nil })
	if err != nil {
		return nil, err
	}
	if stream != (access == service.FileAccessStream) {
		return nil, object.ErrInvalidFileAccessMethod
	}
	return f, nil
}

// libraryFile is libraryObject for a File object.
func libraryFile(f object.FileAccessor) bool {
	o, ok := f.(object.Object)
	return ok && libraryObject(o)
}

// atomicReadFile serves AtomicReadFile (clause 14.1). A reply larger than
// the requester accepts is segmented or aborted by the responder.
//
// The file is asked for at most one octet (stream access) or one record
// (record access, each record takes at least one octet of the reply) more
// than the reply to this requester can carry. A reply with more is not
// sent, so the answer is the one the requested count would get, and the
// file copies nothing that cannot be sent.
func (s *Server) atomicReadFile(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	r, err := service.DecodeAtomicReadFile(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	f, err := s.fileFor(ctx, r.File, r.Access)
	if err != nil {
		return fail(err)
	}
	count := min(r.Count, uint32(max(s.responseBudget(req), 0))+1)
	ack, err := callObject(ctx, s, !libraryFile(f), r.File, func(context.Context) (ack service.AtomicReadFileACK, err error) {
		ack.Access, ack.StartPosition = r.Access, r.StartPosition
		if r.Access == service.FileAccessStream {
			ack.Data, ack.EndOfFile, err = f.ReadStream(r.StartPosition, count)
		} else {
			ack.Records, ack.EndOfFile, err = f.ReadRecords(r.StartPosition, count)
			ack.RecordCount = uint32(len(ack.Records))
		}
		return ack, err
	})
	if err != nil {
		return fail(err)
	}
	payload, err := service.EncodeAtomicReadFileACK(ack)
	if err != nil {
		return fail(err)
	}
	return complexACK(payload)
}

// atomicWriteFile serves AtomicWriteFile (clause 14.2); the ACK carries
// the position the data was written at (the end of the file for -1). The
// application's BeforeWrite hook is asked first (see fileWrite).
func (s *Server) atomicWriteFile(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	r, err := service.DecodeAtomicWriteFile(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	f, err := s.fileFor(ctx, r.File, r.Access)
	if err != nil {
		return fail(err)
	}
	if h := s.cfg.hooks.BeforeWrite; h != nil {
		if err := s.hook(ctx, "BeforeWrite", func(ctx context.Context) error { return h(ctx, r.File, fileWrite(r)) }); err != nil {
			return fail(err)
		}
		if s.late(ctx, "BeforeWrite", false) {
			return fail(errLateHook)
		}
	}
	at, err := callObject(ctx, s, !libraryFile(f), r.File, func(context.Context) (int32, error) {
		if r.Access == service.FileAccessStream {
			return f.WriteStream(r.StartPosition, r.Data)
		}
		return f.WriteRecords(r.StartPosition, r.Records)
	})
	if err != nil {
		return fail(err)
	}
	payload, err := service.EncodeAtomicWriteFileACK(service.AtomicWriteFileACK{Access: r.Access, StartPosition: at})
	if err != nil {
		return fail(err)
	}
	return complexACK(payload)
}

// fileWrite describes an AtomicWriteFile to the BeforeWrite hook: a write
// of File_Size whose value is a constructed value holding the start
// position (Signed) followed by the data (one Octet String for stream
// access, one per record for record access).
func fileWrite(r service.AtomicWriteFileRequest) object.Write {
	els := []bacnet.Element{{Value: bacnet.SignedValue(int64(r.StartPosition))}}
	if r.Access == service.FileAccessStream {
		els = append(els, bacnet.Element{Value: bacnet.ApplicationValue{Kind: bacnet.ValueOctetString, OctetString: r.Data}})
	} else {
		for _, rec := range r.Records {
			els = append(els, bacnet.Element{Value: bacnet.ApplicationValue{Kind: bacnet.ValueOctetString, OctetString: rec}})
		}
	}
	return object.Write{
		Property: bacnet.PropertyReference{Identifier: bacnet.PropertyFileSize},
		Value:    bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: els},
	}
}

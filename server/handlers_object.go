// SPDX-License-Identifier: MIT

package server

import (
	"context"
	"errors"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/apdu"
	"github.com/otfabric/go-bacnet/server/object"
	"github.com/otfabric/go-bacnet/service"
)

// changeList serves AddListElement and RemoveListElement (clauses 15.1,
// 15.2). A failure names the first element that failed in a
// ChangeList-Error.
func (s *Server) changeList(ctx context.Context, req *apdu.ConfirmedRequest, add bool) result {
	r, err := service.DecodeListElementRequest(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	o, ok := s.dev.Object(r.Object)
	if !ok {
		return fail(listFailure(object.ErrUnknownObject, 0))
	}
	id := s.canonical(r.Object)
	lm, ok := o.(object.ListModifier)
	if !ok {
		// bacnet-stack answers property-is-not-a-list for an object
		// without list support (h_list_element.c); an unknown property
		// keeps its own error.
		if _, err := s.readObject(ctx, id, o, bacnet.PropertyReference{Identifier: r.Property.Identifier}); err != nil {
			return fail(listFailure(err, 0))
		}
		return fail(listFailure(object.ErrPropertyIsNotAList, 0))
	}
	if h := s.cfg.hooks.BeforeWrite; h != nil {
		w := object.Write{Property: r.Property, Value: bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: r.Elements}}
		if err := s.hook(ctx, "BeforeWrite", func(ctx context.Context) error { return h(ctx, id, w) }); err != nil {
			return fail(listFailure(err, 0))
		}
		if s.late(ctx, "BeforeWrite", false) {
			return fail(listFailure(errLateHook, 0))
		}
	}
	change := lm.RemoveListElements
	if add {
		change = lm.AddListElements
	}
	if _, err := callObject(ctx, s, runsApplicationCode(o), id, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, change(ctx, r.Property, r.Elements)
	}); err != nil {
		var le *object.ListError
		if errors.As(err, &le) {
			return fail(listFailure(le.Err, le.First))
		}
		return fail(listFailure(err, 0))
	}
	return ack()
}

func listFailure(err error, first uint32) error {
	e := object.AsError(err)
	return &createObjectError{class: e.Class, code: e.Code, first: first}
}

func (s *Server) addListElement(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	return s.changeList(ctx, req, true)
}

func (s *Server) removeListElement(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	return s.changeList(ctx, req, false)
}

// createObject serves CreateObject (clause 15.3) with the application's
// factories. Initial values are written in order; when one fails the
// object is removed again and the error names that value, as bacnet-stack
// does (create_object.c).
func (s *Server) createObject(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	r, err := service.DecodeCreateObject(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	var t bacnet.ObjectType
	var inst *uint32
	switch {
	case r.ObjectIdentifier != nil:
		t = r.ObjectIdentifier.Type
		if r.ObjectIdentifier.Instance != bacnet.WildcardInstance {
			i := r.ObjectIdentifier.Instance
			inst = &i
		}
	case r.ObjectType != nil:
		t = *r.ObjectType
	default:
		return fail(&rejectError{bacnet.RejectReasonMissingRequiredParameter})
	}
	name := ""
	for i, pv := range r.InitialValues {
		if pv.Property.Identifier != bacnet.PropertyObjectName {
			continue
		}
		if pv.Value.Kind != bacnet.ValueCharacterString || pv.Value.Character.Value == "" || pv.Property.ArrayIndex != nil {
			return fail(createFailure(object.ErrInvalidDataType, uint32(i+1)))
		}
		name = pv.Value.Character.Value
		if _, taken := s.dev.ObjectByName(name); taken {
			return fail(createFailure(object.ErrDuplicateName, uint32(i+1)))
		}
	}
	// The factory is the application's: an object it returns after the
	// request's deadline is not added.
	made, err := callObject(ctx, s, true, bacnet.ObjectIdentifier{Type: t, Instance: bacnet.WildcardInstance}, func(ctx context.Context) (created, error) {
		o, err := s.dev.CreateContext(ctx, t, inst, name)
		if err != nil {
			return created{}, err
		}
		return created{o, o.Identifier()}, nil
	})
	if err != nil {
		return fail(createFailure(err, 0))
	}
	o, id := made.o, made.id
	for i, pv := range r.InitialValues {
		switch pv.Property.Identifier {
		case bacnet.PropertyObjectName:
			continue
		case bacnet.PropertyObjectIdentifier, bacnet.PropertyObjectType:
			// Fixed at creation; a matching value is accepted.
			cur, _ := s.readObject(ctx, id, o, pv.Property)
			if sameApp(cur, pv.Value) {
				continue
			}
			_ = s.removeObject(ctx, id)
			return fail(createFailure(object.ErrWriteAccessDenied, uint32(i+1)))
		default:
			// Written below.
		}
		w := object.Write{Property: pv.Property, Value: pv.Value}
		if pv.Priority != nil {
			w.Priority = *pv.Priority
		}
		if err := s.writeObject(ctx, id, o, w); err != nil {
			_ = s.removeObject(ctx, id)
			return fail(createFailure(err, uint32(i+1)))
		}
	}
	payload, err := service.EncodeCreateObjectACK(service.CreateObjectACK{Object: id})
	if err != nil {
		return fail(err)
	}
	return complexACK(payload)
}

// created is an object CreateObject made, with its identifier.
type created struct {
	o  object.Object
	id bacnet.ObjectIdentifier
}

// removeObject removes the object id from the Device, which takes the
// object out of its table before it takes its notifier out of the object:
// the second is the code of an object of the application's own type, which
// the server does not wait for past the request's deadline. The removal
// itself does not depend on it, nor on the request's context.
func (s *Server) removeObject(ctx context.Context, id bacnet.ObjectIdentifier) error {
	o, ok := s.dev.Object(id)
	if !ok {
		return object.ErrUnknownObject
	}
	if libraryObject(o) {
		return s.dev.Remove(id)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.apduTimeout)
	defer cancel()
	_, err := callObject(ctx, s, true, id, func(context.Context) (struct{}, error) { return struct{}{}, s.dev.Remove(id) })
	if errors.Is(err, errObjectOverrun) {
		if _, still := s.dev.Object(id); !still {
			return nil
		}
	}
	return err
}

func sameApp(a, b bacnet.ApplicationValue) bool {
	x, err1 := bacnet.AppendApplicationValue(nil, a)
	y, err2 := bacnet.AppendApplicationValue(nil, b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func createFailure(err error, first uint32) error {
	e := object.AsError(err)
	return &createObjectError{class: e.Class, code: e.Code, first: first}
}

// deleteObject serves DeleteObject (clause 15.4): only objects created
// with CreateObject, or marked deletable by the application, can be
// deleted, and never the Device object (bacnet-stack answers
// object-deletion-not-permitted, device.c).
func (s *Server) deleteObject(ctx context.Context, req *apdu.ConfirmedRequest, _ peer) result {
	r, err := service.DecodeDeleteObject(req.Payload, s.limits)
	if err != nil {
		return rejectFor(err)
	}
	o, ok := s.dev.Object(r.Object)
	if !ok {
		return fail(object.ErrUnknownObject)
	}
	id := s.canonical(r.Object)
	d, ok := o.(object.Deletable)
	if !ok || id == s.dev.Identifier() {
		return fail(object.ErrNotDeletable)
	}
	if deletable, err := callObject(ctx, s, !libraryObject(o), id, func(context.Context) (bool, error) { return d.Deletable(), nil }); err != nil {
		return fail(err)
	} else if !deletable {
		return fail(object.ErrNotDeletable)
	}
	if h := s.cfg.hooks.BeforeDelete; h != nil {
		if err := s.hook(ctx, "BeforeDelete", func(ctx context.Context) error { return h(ctx, id) }); err != nil {
			return fail(err)
		}
		if s.late(ctx, "BeforeDelete", false) {
			return fail(errLateHook)
		}
	}
	if err := s.removeObject(ctx, id); err != nil {
		return fail(err)
	}
	s.cov.objectRemoved(id)
	return ack()
}

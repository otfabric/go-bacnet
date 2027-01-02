// SPDX-License-Identifier: MIT

package object

import (
	"context"
	"reflect"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/otfabric/go-bacnet"
)

// Device system status values (BACnetDeviceStatus).
const (
	StatusOperational         uint32 = 0
	StatusOperationalReadOnly uint32 = 1
	StatusNonOperational      uint32 = 4
)

// Protocol constants of the Device object.
const (
	// ProtocolVersion is the BACnet protocol version (clause 12.11).
	ProtocolVersion = 1
	// DefaultProtocolRevision is the revision of the baseline edition
	// (docs/STANDARD_BASELINE.md).
	DefaultProtocolRevision = 31
	// servicesSupportedBits and objectTypesSupportedBits are the lengths of
	// Protocol_Services_Supported and Protocol_Object_Types_Supported for
	// that revision (as bacnet-stack sizes them for revisions 29 and later).
	servicesSupportedBits    = 50
	objectTypesSupportedBits = 65
)

// Runtime is what the server provides to its Device: values of Device
// properties that belong to the protocol engine, not to the object model.
type Runtime interface {
	// ServicesSupported returns the bit positions of
	// Protocol_Services_Supported (BACnetServicesSupported) that are set.
	ServicesSupported() []int
	MaxAPDULengthAccepted() uint16
	// Segmentation returns BACnetSegmentation: 0 both, 3 none.
	Segmentation() uint32
	MaxSegmentsAccepted() uint32
	APDUTimeout() time.Duration
	APDUSegmentTimeout() time.Duration
	APDURetries() int
	// ActiveCOVSubscriptions returns the encoded list of
	// BACnetCOVSubscription (each one element per field group).
	ActiveCOVSubscriptions() []bacnet.Element
	Now() time.Time
}

// WriteGuard is an optional part of a Runtime. When the bound Runtime
// implements it, writes that objects of the Device make to other objects
// (a Schedule writing its List_Of_Object_Property_References) are checked
// with BeforeWrite first; a returned error leaves the property unchanged.
// The server implements it with its BeforeWrite hook.
type WriteGuard interface {
	BeforeWrite(ctx context.Context, obj bacnet.ObjectIdentifier, w Write) error
}

// guardedWrite applies w to o after the bound Runtime's WriteGuard, if
// any, allowed it. Once ctx has ended neither is called: both may be the
// application's code.
func (d *Device) guardedWrite(ctx context.Context, o Object, w Write) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.tmu.RLock()
	rt := d.rt
	d.tmu.RUnlock()
	if g, ok := rt.(WriteGuard); ok {
		if err := g.BeforeWrite(ctx, o.Identifier(), w); err != nil {
			return err
		}
	}
	return o.WriteProperty(ctx, w)
}

// DeviceConfig configures a Device object.
type DeviceConfig struct {
	Instance                   uint32
	Name                       string
	VendorID                   uint16
	VendorName                 string
	ModelName                  string
	FirmwareRevision           string
	ApplicationSoftwareVersion string
	Description                string
	Location                   string
	SerialNumber               string
	// ProtocolRevision defaults to DefaultProtocolRevision.
	ProtocolRevision uint32
	// MaxObjects bounds the object table, the Device included (default
	// 65535); CreateObject beyond it fails with resources/no-space-for-object.
	MaxObjects int
}

// Factory creates an object for CreateObject. instance is the requested or
// chosen instance; the initial values are applied by the server afterwards
// with WriteProperty.
type Factory func(instance uint32, name string) (Object, error)

// Device is the Device object and the table of every object of the device.
//
// Lock order. tmu guards the table and is never held across a call into an
// object (Name, SetNotifier, a Base's lock): a goroutine that holds an
// object's lock may read the table (a property Get of the Device, event
// evaluation looking up a Notification Class), so whoever holds tmu must
// not wait for an object. The table therefore keeps the registered name of
// every object itself (nameOf), and Rename changes the object's own name
// after it has released tmu; rmu makes two Renames take turns, so that the
// table and the object end with the same name.
type Device struct {
	*Base
	cfg DeviceConfig

	// rmu serialises Rename. It is taken before tmu and before an object's
	// lock, and nothing is called with it held but those two.
	rmu sync.Mutex

	tmu      sync.RWMutex
	objects  map[bacnet.ObjectIdentifier]Object
	names    map[string]bacnet.ObjectIdentifier
	nameOf   map[bacnet.ObjectIdentifier]string // the name each object is registered under
	revision uint32
	// list is the order of Object_List, nil until it is asked for after a
	// change of the table; replaced, never changed in place.
	list      []bacnet.ObjectIdentifier
	factories map[bacnet.ObjectType]Factory
	status    uint32

	omu       sync.Mutex
	observers []*observer // replaced, never changed in place
	dropped   atomic.Uint64

	rt Runtime
}

// NewDevice returns a Device object with an empty object table.
func NewDevice(cfg DeviceConfig) (*Device, error) {
	if cfg.Instance >= bacnet.MaxObjectInstance {
		return nil, errorf("device instance %d out of range", cfg.Instance)
	}
	if cfg.Name == "" {
		return nil, errorf("device name required")
	}
	if cfg.ProtocolRevision == 0 {
		cfg.ProtocolRevision = DefaultProtocolRevision
	}
	if cfg.MaxObjects <= 0 {
		cfg.MaxObjects = 65535
	}
	id := bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: cfg.Instance}
	d := &Device{
		Base:      NewBase(id, cfg.Name),
		cfg:       cfg,
		objects:   make(map[bacnet.ObjectIdentifier]Object),
		names:     make(map[string]bacnet.ObjectIdentifier),
		nameOf:    make(map[bacnet.ObjectIdentifier]string),
		factories: make(map[bacnet.ObjectType]Factory),
	}
	d.objects[id] = d
	d.names[cfg.Name] = id
	d.nameOf[id] = cfg.Name
	d.defineProperties()
	return d, nil
}

func (d *Device) defineProperties() {
	str := func(s string) *Property { return &Property{Required: true, Value: charString(s)} }
	d.define(bacnet.PropertySystemStatus, &Property{Required: true, Get: func() bacnet.ApplicationValue { return bacnet.EnumValue(d.systemStatus()) }})
	d.define(bacnet.PropertyVendorName, str(d.cfg.VendorName))
	d.define(bacnet.PropertyVendorIdentifier, &Property{Required: true, Value: bacnet.UnsignedValue(uint64(d.cfg.VendorID))})
	d.define(bacnet.PropertyModelName, str(d.cfg.ModelName))
	d.define(bacnet.PropertyFirmwareRevision, str(d.cfg.FirmwareRevision))
	d.define(bacnet.PropertyApplicationSoftwareVersion, str(d.cfg.ApplicationSoftwareVersion))
	if d.cfg.Location != "" {
		d.define(bacnet.PropertyLocation, &Property{Value: charString(d.cfg.Location), Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueCharacterString}})
	}
	if d.cfg.Description != "" {
		d.define(bacnet.PropertyDescription, &Property{Value: charString(d.cfg.Description), Writable: true, Kinds: []bacnet.ValueKind{bacnet.ValueCharacterString}})
	}
	if d.cfg.SerialNumber != "" {
		d.define(bacnet.PropertySerialNumber, &Property{Value: charString(d.cfg.SerialNumber)})
	}
	d.define(bacnet.PropertyProtocolVersion, &Property{Required: true, Value: bacnet.UnsignedValue(ProtocolVersion)})
	d.define(bacnet.PropertyProtocolRevision, &Property{Required: true, Value: bacnet.UnsignedValue(uint64(d.cfg.ProtocolRevision))})
	d.define(bacnet.PropertyProtocolServicesSupported, &Property{Required: true, Get: d.servicesSupported})
	d.define(bacnet.PropertyProtocolObjectTypesSupported, &Property{Required: true, Get: d.objectTypesSupported})
	d.define(bacnet.PropertyObjectList, &Property{Required: true, Array: true, Get: d.objectList})
	d.define(bacnet.PropertyMaxAPDULength, &Property{Required: true, Get: func() bacnet.ApplicationValue {
		return bacnet.UnsignedValue(uint64(d.runtimeOr(func(r Runtime) any { return r.MaxAPDULengthAccepted() }, uint16(1476)).(uint16)))
	}})
	d.define(bacnet.PropertySegmentation, &Property{Required: true, Get: func() bacnet.ApplicationValue {
		return bacnet.EnumValue(d.runtimeOr(func(r Runtime) any { return r.Segmentation() }, uint32(3)).(uint32))
	}})
	d.define(bacnet.PropertyMaxSegmentsAccepted, &Property{Get: func() bacnet.ApplicationValue {
		return bacnet.UnsignedValue(uint64(d.runtimeOr(func(r Runtime) any { return r.MaxSegmentsAccepted() }, uint32(0)).(uint32)))
	}})
	d.define(bacnet.PropertyAPDUSegmentTimeout, &Property{Get: func() bacnet.ApplicationValue {
		return bacnet.UnsignedValue(uint64(d.runtimeOr(func(r Runtime) any { return r.APDUSegmentTimeout() }, 2*time.Second).(time.Duration).Milliseconds()))
	}})
	d.define(bacnet.PropertyAPDUTimeout, &Property{Required: true, Get: func() bacnet.ApplicationValue {
		return bacnet.UnsignedValue(uint64(d.runtimeOr(func(r Runtime) any { return r.APDUTimeout() }, 3*time.Second).(time.Duration).Milliseconds()))
	}})
	d.define(bacnet.PropertyNumberOfAPDURetries, &Property{Required: true, Get: func() bacnet.ApplicationValue {
		return bacnet.UnsignedValue(uint64(d.runtimeOr(func(r Runtime) any { return r.APDURetries() }, 3).(int)))
	}})
	d.define(bacnet.PropertyDeviceAddressBinding, &Property{Required: true, Value: bacnet.ApplicationValue{Kind: bacnet.ValueConstructed}})
	d.define(bacnet.PropertyDatabaseRevision, &Property{Required: true, Get: func() bacnet.ApplicationValue {
		return bacnet.UnsignedValue(uint64(d.DatabaseRevision()))
	}})
	d.define(bacnet.PropertyLocalDate, &Property{Get: func() bacnet.ApplicationValue { return bacnet.DateValue(dateOf(d.now())) }})
	d.define(bacnet.PropertyLocalTime, &Property{Get: func() bacnet.ApplicationValue { return bacnet.TimeValue(timeOf(d.now())) }})
	d.define(bacnet.PropertyActiveCOVSubscriptions, &Property{Get: func() bacnet.ApplicationValue {
		var els []bacnet.Element
		if r := d.runtime(); r != nil {
			els = r.ActiveCOVSubscriptions()
		}
		return bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: els}
	}})
}

// Config returns the configuration the Device was built with.
func (d *Device) Config() DeviceConfig { return d.cfg }

// Bind connects the Device to the server that serves it. The server calls
// it; a Device can be served by one server at a time.
func (d *Device) Bind(rt Runtime) {
	d.tmu.Lock()
	d.rt = rt
	d.tmu.Unlock()
	if u, ok := rt.(detachUser); ok {
		u.UseDetach(d.detach)
	}
}

func (d *Device) runtime() Runtime {
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	return d.rt
}

func (d *Device) runtimeOr(fn func(Runtime) any, def any) any {
	if r := d.runtime(); r != nil {
		return fn(r)
	}
	return def
}

func (d *Device) now() time.Time {
	if r := d.runtime(); r != nil {
		return r.Now()
	}
	return time.Now()
}

func (d *Device) systemStatus() uint32 {
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	return d.status
}

// SetSystemStatus sets System_Status.
func (d *Device) SetSystemStatus(s uint32) {
	d.tmu.Lock()
	d.status = s
	d.tmu.Unlock()
}

func (d *Device) servicesSupported() bacnet.ApplicationValue {
	set := map[int]bool{}
	if r := d.runtime(); r != nil {
		for _, b := range r.ServicesSupported() {
			set[b] = true
		}
	}
	return bitString(servicesSupportedBits, func(i int) bool { return set[i] })
}

func (d *Device) objectTypesSupported() bacnet.ApplicationValue {
	set := map[int]bool{}
	d.tmu.RLock()
	for id := range d.objects {
		set[int(id.Type)] = true
	}
	for t := range d.factories {
		set[int(t)] = true
	}
	d.tmu.RUnlock()
	return bitString(objectTypesSupportedBits, func(i int) bool { return set[i] })
}

// objectList is Object_List: the Device first, then by type and instance.
func (d *Device) objectList() bacnet.ApplicationValue {
	ids := d.identifiers()
	els := make([]bacnet.Element, len(ids))
	for i, id := range ids {
		els[i] = bacnet.Element{Value: bacnet.ObjectIDValue(id)}
	}
	return bacnet.ApplicationValue{Kind: bacnet.ValueConstructed, Elements: els}
}

// ObjectIdentifiers returns every object, the Device first.
func (d *Device) ObjectIdentifiers() []bacnet.ObjectIdentifier { return slices.Clone(d.identifiers()) }

// identifiers is ObjectIdentifiers without a copy: the caller changes nothing.
func (d *Device) identifiers() []bacnet.ObjectIdentifier {
	d.tmu.RLock()
	ids := d.list
	d.tmu.RUnlock()
	if ids != nil {
		return ids
	}
	d.tmu.Lock()
	defer d.tmu.Unlock()
	if d.list == nil { // no other caller was first
		d.list = d.sortedIdentifiers()
	}
	return d.list
}

// sortedIdentifiers is called with tmu held.
func (d *Device) sortedIdentifiers() []bacnet.ObjectIdentifier {
	ids := make([]bacnet.ObjectIdentifier, 1, len(d.objects))
	ids[0] = d.Identifier()
	for id := range d.objects {
		if id != ids[0] {
			ids = append(ids, id)
		}
	}
	rest := ids[1:]
	sort.Slice(rest, func(i, j int) bool {
		if rest[i].Type != rest[j].Type {
			return rest[i].Type < rest[j].Type
		}
		return rest[i].Instance < rest[j].Instance
	})
	return ids
}

// ReadProperty implements Object. One item of Object_List, or its length,
// is read without building the others.
func (d *Device) ReadProperty(ctx context.Context, ref bacnet.PropertyReference) (bacnet.ApplicationValue, error) {
	if ref.Identifier != bacnet.PropertyObjectList || ref.ArrayIndex == nil {
		return d.Base.ReadProperty(ctx, ref)
	}
	d.mu.RLock()
	p := d.props[ref.Identifier]
	d.mu.RUnlock()
	if !p.own {
		return d.Base.ReadProperty(ctx, ref) // redefined by the application
	}
	ids, i := d.identifiers(), *ref.ArrayIndex
	switch {
	case i == 0:
		return bacnet.UnsignedValue(uint64(len(ids))), nil
	case uint64(i) > uint64(len(ids)):
		return bacnet.ApplicationValue{}, ErrInvalidArrayIndex
	}
	return bacnet.ObjectIDValue(ids[i-1]), nil
}

// DatabaseRevision returns Database_Revision. It increases when an object
// is added, removed or renamed (clause 12.11).
func (d *Device) DatabaseRevision() uint32 {
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	return d.revision
}

// Add adds an object. Identifier and name must be unique in the device
// (clause 12.1); the Device installs its change notifier in the object, and
// does not keep an object whose SetNotifier panics.
func (d *Device) Add(o Object) error {
	id := o.Identifier()
	name := o.Name()
	if id.Type == bacnet.ObjectTypeDevice {
		return errorf("a device holds one Device object")
	}
	if name == "" {
		return errorf("object %v has no name", id)
	}
	d.tmu.Lock()
	if _, ok := d.objects[id]; ok {
		d.tmu.Unlock()
		return ErrObjectExists
	}
	if _, ok := d.names[name]; ok {
		d.tmu.Unlock()
		return ErrDuplicateName
	}
	if len(d.objects) >= d.cfg.MaxObjects {
		d.tmu.Unlock()
		return ErrNoSpaceForObject
	}
	d.objects[id] = o
	d.names[name] = id
	d.nameOf[id] = name
	d.list = nil
	d.revision++
	d.tmu.Unlock()
	if n, ok := o.(Notifying); ok {
		installed := false
		defer func() {
			if !installed { // SetNotifier, the application's code, panicked
				_, _ = d.detach(id, o)
			}
		}()
		n.SetNotifier(d.dispatch)
		installed = true
	}
	d.dispatch(Change{Object: d.Identifier(), Properties: []bacnet.PropertyIdentifier{bacnet.PropertyObjectList, bacnet.PropertyDatabaseRevision}})
	return nil
}

// Remove removes an object. The Device itself cannot be removed. The COV
// subscriptions on the object end, as after DeleteObject: an object added
// later under the same identifier has none until it is subscribed to.
func (d *Device) Remove(id bacnet.ObjectIdentifier) error {
	o, err := d.Detach(id)
	if err != nil {
		return err
	}
	if n, ok := o.(Notifying); ok {
		n.SetNotifier(nil)
	}
	return nil
}

// Detach is Remove without a call of the object: it takes the object out of
// the Device, ends the COV subscriptions on it and returns it, with the
// notifier it was given still set. The caller calls SetNotifier(nil)
// (Notifying) itself. The server uses it, so that an object whose code does
// not return can be removed.
func (d *Device) Detach(id bacnet.ObjectIdentifier) (Object, error) { return d.detach(id, nil) }

// detach is Detach of the object want only, unless that is nil: another
// object that has the identifier by now stays, and the answer is
// ErrUnknownObject. The check and the removal are one step.
func (d *Device) detach(id bacnet.ObjectIdentifier, want Object) (Object, error) {
	if id == d.Identifier() {
		return nil, ErrNotDeletable
	}
	d.tmu.Lock()
	o, ok := d.objects[id]
	if !ok || want != nil && !same(o, want) {
		d.tmu.Unlock()
		return nil, ErrUnknownObject
	}
	// The name comes from the table, not from the object: its lock may be
	// held by a goroutine that is waiting to read the table.
	delete(d.objects, id)
	delete(d.names, d.nameOf[id])
	delete(d.nameOf, id)
	d.list = nil
	d.revision++
	d.tmu.Unlock()
	// Like dispatch: with no lock of the Device held.
	if s, ok := d.runtime().(removalSink); ok {
		s.ObjectRemoved(id, o)
	}
	d.dispatch(Change{Object: d.Identifier(), Properties: []bacnet.PropertyIdentifier{bacnet.PropertyObjectList, bacnet.PropertyDatabaseRevision}})
	return o, nil
}

// same reports whether a and b are the same object. Two values of one type
// that cannot be compared are taken to be.
func same(a, b Object) bool {
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	return !reflect.ValueOf(a).Comparable() || !reflect.ValueOf(b).Comparable() || a == b
}

// IdentifierByName returns the identifier under which the object named name
// is in the Device. It calls nothing of the object.
func (d *Device) IdentifierByName(name string) (bacnet.ObjectIdentifier, bool) {
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	id, ok := d.names[name]
	return id, ok
}

// Rename changes the Object_Name of an object, keeping names unique. The
// table takes the new name first and the object right after it; a read in
// between finds the object under its new name while Object_Name still
// returns the old one.
func (d *Device) Rename(id bacnet.ObjectIdentifier, name string) error {
	if name == "" {
		return ErrValueOutOfRange
	}
	if changed, err := d.rename(id, name); !changed {
		return err
	}
	// Dispatched with no lock of the Device held.
	d.dispatch(Change{Object: id, Properties: []bacnet.PropertyIdentifier{bacnet.PropertyObjectName}})
	return nil
}

// rename is Rename without the notification. It reports whether the name
// changed.
func (d *Device) rename(id bacnet.ObjectIdentifier, name string) (changed bool, err error) {
	d.rmu.Lock()
	defer d.rmu.Unlock()
	d.tmu.Lock()
	o, ok := d.objects[id]
	if !ok {
		d.tmu.Unlock()
		return false, ErrUnknownObject
	}
	if other, taken := d.names[name]; taken {
		d.tmu.Unlock()
		if other == id {
			return false, nil
		}
		return false, ErrDuplicateName
	}
	b, ok := baseOf(o)
	if !ok {
		d.tmu.Unlock()
		return false, ErrWriteAccessDenied
	}
	delete(d.names, d.nameOf[id])
	d.names[name] = id
	d.nameOf[id] = name
	d.revision++
	d.tmu.Unlock()
	// The object's lock is taken only now that the table is free (see the
	// lock order on Device).
	b.setName(name)
	return true, nil
}

type baser interface{ base() *Base }

func (b *Base) base() *Base { return b }

func baseOf(o Object) (*Base, bool) {
	if x, ok := o.(baser); ok {
		return x.base(), true
	}
	return nil, false
}

// Object returns the object with the given identifier. The Device's own
// identifier and the wildcard instance (4194303) both return the Device.
func (d *Device) Object(id bacnet.ObjectIdentifier) (Object, bool) {
	if id.Type == bacnet.ObjectTypeDevice && id.Instance == bacnet.WildcardInstance {
		return d, true
	}
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	o, ok := d.objects[id]
	return o, ok
}

// ObjectByName returns the object with the given Object_Name.
func (d *Device) ObjectByName(name string) (Object, bool) {
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	id, ok := d.names[name]
	if !ok {
		return nil, false
	}
	return d.objects[id], true
}

// RegisterFactory enables CreateObject for an object type.
func (d *Device) RegisterFactory(t bacnet.ObjectType, f Factory) {
	d.tmu.Lock()
	d.factories[t] = f
	d.tmu.Unlock()
}

// Create creates an object with a registered factory. instance nil picks
// the lowest free instance. The object is added to the device.
func (d *Device) Create(t bacnet.ObjectType, instance *uint32, name string) (Object, error) {
	return d.CreateContext(context.Background(), t, instance, name)
}

// CreateContext is Create bounded by ctx: an object that its factory
// returned, or that took its notifier (Notifying), after ctx ended is not
// kept, and the context's error is returned. The
// server creates the objects of CreateObject with it, with the request's
// context.
func (d *Device) CreateContext(ctx context.Context, t bacnet.ObjectType, instance *uint32, name string) (Object, error) {
	d.tmu.RLock()
	f, ok := d.factories[t]
	d.tmu.RUnlock()
	if !ok {
		// As bacnet-stack's create_object_process: a type the device has
		// objects of but cannot create is dynamic-creation-not-supported,
		// any other type unsupported-object-type.
		if t != bacnet.ObjectTypeDevice && d.hasType(t) {
			return nil, ErrNotCreatable
		}
		return nil, ErrUnsupportedType
	}
	var inst uint32
	if instance != nil {
		inst = *instance
		if inst >= bacnet.MaxObjectInstance {
			return nil, ErrValueOutOfRange
		}
		if _, exists := d.Object(bacnet.ObjectIdentifier{Type: t, Instance: inst}); exists {
			return nil, ErrObjectExists
		}
	} else {
		d.tmu.RLock()
		for {
			if _, used := d.objects[bacnet.ObjectIdentifier{Type: t, Instance: inst}]; !used {
				break
			}
			inst++
		}
		d.tmu.RUnlock()
	}
	if name == "" {
		name = t.String() + "-" + itoa(inst)
		for i := 1; ; i++ {
			if _, taken := d.ObjectByName(name); !taken {
				break
			}
			name = t.String() + "-" + itoa(inst) + "-" + itoa(uint32(i))
		}
	}
	o, err := f(inst, name)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b, ok := baseOf(o); ok {
		b.SetDeletable(true)
	}
	id := o.Identifier()
	if err := d.Add(o); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		if _, gone := d.detach(id, o); gone == nil {
			if n, ok := o.(Notifying); ok {
				n.SetNotifier(nil)
			}
		}
		return nil, err
	}
	return o, nil
}

func (d *Device) hasType(t bacnet.ObjectType) bool {
	d.tmu.RLock()
	defer d.tmu.RUnlock()
	for id := range d.objects {
		if id.Type == t {
			return true
		}
	}
	return false
}

func itoa(u uint32) string {
	if u == 0 {
		return "0"
	}
	var b [10]byte
	i := len(b)
	for u > 0 {
		i--
		b[i] = byte('0' + u%10)
		u /= 10
	}
	return string(b[i:])
}

// WriteProperty implements Object for the Device object. Object_Name is
// not writable over the network (write-access-denied); the application
// renames objects with Rename, which keeps names unique.
func (d *Device) WriteProperty(ctx context.Context, w Write) error {
	if w.Property.Identifier == bacnet.PropertyObjectName {
		return ErrWriteAccessDenied
	}
	return d.Base.WriteProperty(ctx, w)
}

func dateOf(t time.Time) bacnet.Date {
	wd := uint8(t.Weekday())
	if wd == 0 {
		wd = 7
	}
	return bacnet.Date{Year: uint8(t.Year() - 1900), Month: uint8(t.Month()), Day: uint8(t.Day()), Weekday: wd}
}

func timeOf(t time.Time) bacnet.Time {
	return bacnet.Time{Hour: uint8(t.Hour()), Minute: uint8(t.Minute()), Second: uint8(t.Second()), Hundredths: uint8(t.Nanosecond() / 1e7)}
}

# Plan

## Current release

go-bacnet v0.10.0: the BACnet/IP client, tested against bacnet-stack,
BACpypes3, legacy BACpypes, BACnet4J, Worldiety, System.IO.BACnet, cB-Sigma,
ulbios and bacnet-js devices, and a server, tested against the bacnet-stack,
BACnet4J, BACpypes3, legacy BACpypes, bacnet-js and ulbios clients
([bacnet-interop v0.18.0](https://github.com/otfabric/bacnet-interop/releases/tag/v0.18.0)).
[RELEASE.md](RELEASE.md) has the changes.

Status: **container-interoperability validated at pin**; **field validation
pending** ([FIELD_VALIDATION.md](docs/FIELD_VALIDATION.md)).

## Client-completeness backlog (closed)

Former P1–P3 items are implemented or explicitly bounded in
[CLIENT_SUPPORT.md](docs/CLIENT_SUPPORT.md) and [API.md](API.md):

| Area | Status |
|---|---|
| Confirmed-service policy vs segmentation capabilities; OperationClass | Done |
| Outcome-unknown for side-effecting services; InvokeConfirmed explicit opts | Done |
| Typed BVLC BDT/FDT + interop where BBMD adapters are executable | Done |
| Network-message codecs; transaction-stable multi-route state | Done |
| MaxAPDU audit; RPM batched (read-only shrink); WPM batch outcomes | Done |
| File stream/record helpers; ReadRange pager | Done |
| List/priority helpers; optional `device` snapshot (`PropertyReader`) | Done |
| Schedule/Calendar/HostNPort constructed types; property decode helpers | Done |
| NotificationParameters practical CHOICEs (incl. life-safety/extended) | Done |
| Optional `WithEventDispatcher`; fault-injection transport (`internal/faulty`) | Done |
| Access/life-safety enums; reviewed ID name maps | Done |
| Audit / Auth / VT | Codec/unit — no peer servers at pin |
| Physical-device campaign | Out of scope for this backlog |

## Current priorities

1. Field validation against physical BACnet/IP devices
   ([FIELD_VALIDATION.md](docs/FIELD_VALIDATION.md) →
   [COMPATIBILITY.md](docs/COMPATIBILITY.md)).
2. Longer soak / combined-fault evidence under load.
3. Optional packaging of bacnet-stack native router in bacnet-interop if
   bip-router topology evidence is insufficient.
4. COV-multiple end to end: `SubscribeCOVMultiple` is a managed subscription
   and delivers whole notifications, but no stack executes the subscription,
   so subscribe → change → notify has not been seen against one device.
5. VT: handle VT-Data sent to the client (a session API). No peer has a VT
   session to test it against.
6. AuthRequest: a typed codec once a stable stack implements the service
   (BACnet4J 7.0 is the first to have one). All five peers refuse it today.
7. Server reverse interop beyond the three client modes: BBMD-to-BBMD
   forwarding, and the object types not in the `device-server-v1` fixture
   (Calendar, Schedule, Structured View, the value types), which no
   independent client reads yet ([docs/SERVER_SUPPORT.md](docs/SERVER_SUPPORT.md)).
8. BBMD: replace the [broadcast suppression](docs/SERVER_SUPPORT.md#broadcast-suppression)
   by something that follows J.4.5 for every copy. Ending a registration that
   seems to lead back to a BBMD is not the way: Annex J of 135-2024 has no
   basis for it (J.5.2.1.2, J.5.2.3), and the signs are not reliable
   (`bbmd.Config.CheckRegistrations` only reports them). Open: what J.5.1 (a
   foreign device is on another subnet than the BBMDs) lets a BBMD refuse.
9. Configuration of a BBMD's table through the Network Port object, as
   135-2024 has it (J.4.4): a typed helper for
   `BBMD_Broadcast_Distribution_Table` in the client, and a Network Port object
   in the server.

## Future

- BACnet/IPv6
- BACnet/SC
- MS/TP transport

# BACnet protocol introduction

For readers who do not know BACnet yet. It explains the words and the shape
of the protocol that the other documents of `go-bacnet` assume. It does not
replace ANSI/ASHRAE 135.

## What it is

BACnet, the Building Automation and Control Network, connects the technical
systems of a building: heating, ventilation, cooling, lighting, access control
and meters. ASHRAE publishes it as ANSI/ASHRAE 135, and it is also ISO
16484-5.

Devices describe themselves with typed **objects** and their **properties**,
not with bare register numbers. Software can therefore find out what a device
has.

`go-bacnet` is a client and a server over BACnet/IP and BACnet/SC. It
implements no routing, MS/TP or BACnet/IPv6, and is not BTL listed;
[LIMITATIONS.md](LIMITATIONS.md) has the details.

## Roles and data model

A supervisory system asks, and a controller in the field answers; the
standard calls them **client** and **server**. One device can be both.

Everything a device has is an object with a type and an instance number, such
as `analog-input, 3`. The object `device, 1001` stands for the device itself,
and its number is unique in the whole network. Objects have properties:

| Property | Example |
|---|---|
| `object-name` | "Supply air temperature" |
| `present-value` | 21.5 |
| `units` | degrees Celsius |
| `status-flags` | in alarm, fault, overridden, out of service |

A value that can be commanded has a **priority array** with 16 places. Several
programs may write, the lowest number wins, and writing NULL gives the place
back. This is why a written value sometimes has no effect.

In this library an object is an `ObjectIdentifier`, a property a
`PropertyReference`, and a value a `bacnet.Value`.

## On the wire

```text
UDP port 47808 (0xBAC0)
  └─ BVLC     BACnet Virtual Link Control: BACnet/IP framing
       └─ NPDU     network layer: routing between BACnet networks
            └─ APDU     application layer: the service and its data
```

| Layer | Role | Package |
|---|---|---|
| UDP | the address of a peer | `bip` |
| BVLC | unicast, broadcast, forwarded messages | `bvlc`, `bbmd` |
| NPDU | local or routed address, hop count | `npdu` |
| APDU | request, answer, error, segment | `apdu` |
| Service | the content of each service | `service` |
| Roles | client and server | `client`, `server` |
| BACnet/SC | WebSockets with TLS in place of UDP | `sc` |

A service is **unconfirmed**, sent without an answer (Who-Is, I-Am), or
**confirmed**, with an **invoke ID** that ties the answer to the request
(ReadProperty, WriteProperty, SubscribeCOV).

Broadcasts do not cross an IP router. A **BBMD** in each subnet passes them on,
and a client in a subnet without one registers with a BBMD as a **foreign
device**.

## A typical exchange

```mermaid
sequenceDiagram
    participant C as Client
    participant D as Device 1001
    C->>D: Who-Is (broadcast)
    D-->>C: I-Am: device 1001, message size, segmentation
    C->>D: ReadProperty device 1001, object-list
    D-->>C: list of objects
    C->>D: ReadProperty analog-input 3, present-value
    D-->>C: 21.5
    C->>D: SubscribeCOV analog-input 3
    D-->>C: accepted
    D-->>C: COV notification: 21.8
```

- A device that refuses answers with an **Error**, a **Reject** or an
  **Abort**, each for a different kind of reason.
- With **COV**, change of value, the device reports changes and the client
  does not have to poll. A subscription ends after its lifetime unless it is
  renewed.

## Terms

| Term | Meaning |
|---|---|
| Object, property | a thing in a device, and one of its attributes |
| Device instance | the number of a device, unique in the network |
| Present value | the current value of an input, output or variable |
| COV | change of value: notification in place of polling |
| Priority array | the 16 places from which a commanded value is chosen |
| BBMD | broadcast management device: passes broadcasts between IP subnets |
| Foreign device | a client registered with a BBMD of another subnet |
| Network number, DNET | the number of a BACnet network behind a router |
| MS/TP | BACnet over RS-485, common in small controllers |
| Segmentation | splitting one long message into several |
| BIBB, PICS | building blocks of functions, and a vendor's statement of what a device supports |
| BTL | BACnet Testing Laboratories: tests and lists devices |

## Security

BACnet/IP has none in practice: whoever reaches UDP port 47808 can read, and
mostly also write. **BACnet/SC**, Secure Connect, replaces UDP with WebSockets
over TLS and gives every device a certificate; the devices meet at a central
**hub**. Keep BACnet/IP away from the internet. [SECURITY.md](SECURITY.md) has
the settings of this library.

## What to read next

- [README.md](README.md): install and a first client
- [API.md](API.md): discovery, routing, foreign device, COV
- [ERRORS.md](ERRORS.md): local and remote errors, writes with an unknown outcome
- [LIMITATIONS.md](LIMITATIONS.md): what is not implemented
- [docs/STANDARD_BASELINE.md](docs/STANDARD_BASELINE.md): the edition of the standard; ANSI/ASHRAE 135
  is sold by [ASHRAE](https://www.ashrae.org/)

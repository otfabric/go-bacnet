# Testing

How each test tier runs and what it needs. `make help` lists every target.
Peer results are in [INTEROP.md](INTEROP.md), the evidence level of each
capability in [docs/CLIENT_SUPPORT.md](docs/CLIENT_SUPPORT.md).

## Tiers

| Tier | Command | Prerequisites | CI |
|---|---|---|---|
| Unit | `make test` | none | `ci.yml`, shared go-ci on Go 1.26–1.27 |
| Race | `make test-race` | none | `ci.yml` |
| Coverage gate | `make coverage` (`make coverage-check` is an alias) | a `bacnet-interop` checkout, for the fixture corpus (below) | `ci.yml`, job Library coverage gate |
| Import boundaries | `make imports` | none | part of the unit tier (`internal/imports`) |
| End to end | `make e2e` | none | part of the unit tier, on Go 1.26–1.27 |
| Chaos | `make chaos` | none | the `TestChaos` tests also run at default load in the unit tier |
| Fuzz | `make fuzz` (`FUZZTIME`, default 5s); `make fuzz-list` prints the targets | none | 10s per target in `ci.yml`; 5m per discovered target in `fuzz-nightly.yml` |
| Benchmarks | `make bench` | none | not run in CI |
| Cross-compile | `make cross` | none | not run in CI |
| 32-bit | `GOARCH=386 go test -count=1 ./...` | a host that executes `386` binaries (linux/amd64) | `fuzz-nightly.yml`, job `test-386` |
| Interop | `make interop-pinned`, or `make interop` | Docker, a `bacnet-interop` checkout; `make interop-pinned` also needs `jq` | `interop.yml` |
| Interop, BACnet/SC | `make interop-sc-pinned`, or `make interop-sc` | Docker, a `bacnet-interop` checkout (the fixture), `jq` for the pinned target | `interop.yml`, job BACnet/SC pinned release peer |
| Dissector oracle | `make dissector` | `tshark` | `interop.yml` |
| Recorded traffic, golden | part of `make test` | none | part of the unit tier |
| Recorded traffic, the two captures over 50 MB | `make captures-extended` | network (kargs.net), 161 MB | not run in CI |
| Recorded traffic, regenerate | `make captures-generate`, `make captures-report` | `tshark`, the originals | not run in CI |

`e2e/` runs the client on a real UDP socket against a device on another,
over loopback. In most tests that device is built in the test from the public codecs (`bvlc`, `npdu`, `apdu`, `service`),
and covers discovery, reads, writes, device errors, timeouts, COV and
concurrent requests. `e2e/hostile_test.go` replaces that device with a hostile
one: malformed frames ahead of a valid answer, out-of-range values in ACKs and
I-Ams, I-Am and COV floods, unsolicited junk and endless or broken
segmentation; the client must refuse or ignore each, within its timeout and
with bounded memory. `client` tests run against scripted in-process devices on
the in-memory transport (`internal/virtual`), and `make chaos` adds faults
(`client/chaos_test.go` and `client/chaos_segack_test.go` for the segmented
request path, described in
[CONTRIBUTING.md](CONTRIBUTING.md#concurrency-tests)). `FuzzClientReceive`
feeds raw datagrams to the client while a request is pending. Independent
devices are reached through the interop tier.

The server has the same tiers. `e2e/server*_test.go` runs the client against
the go-bacnet server over loopback UDP: every served service, one object of each
built-in type read with ReadPropertyMultiple ALL, and the BBMD (foreign
device, tables). With `BACNET_SERVER_FRAMES_DIR` set those tests record
every datagram the server sends, which `make dissector` passes to tshark;
`server/*_internal_test.go` sends encoded requests to a server on the
in-memory transport for the paths a client does not produce (segmentation
faults, repeats, a full worker queue, hooks, malformed frames).
`TestChaosServer` (`make chaos`) runs concurrent requesters with
retransmissions and junk while objects change. `FuzzServerReceive` feeds two
raw datagrams to a serving device, and `FuzzHandleBVLC` arbitrary BVLC
messages to a BBMD. `FuzzParseBVLCSC` feeds arbitrary octets to the
internal BVLC-SC codec (`internal/bvlcsc`): every accepted message encodes
back to the same octets, and every refusal names the BVLC-Result NAK error
code. `FuzzNodeHandle` feeds arbitrary messages from a hub to a connected
BACnet/SC node (`sc`): no panic, every answer is a well-formed BVLC-SC
message, and every delivery an Annex J frame from a VMAC. `FuzzHubHandle`
feeds arbitrary messages from a node to the hub function: no panic, every
answer and every forwarded message is a well-formed BVLC-SC message, and
what reaches another node carries the sender's VMAC as its origin and a
destination only when it is a broadcast.

The BACnet/SC node is tested in `testing/synctest` bubbles against scripted
hub functions over in-memory TLS 1.3 pipes (`internal/sctest`): connection
establishment, VMAC collision, refusals, heartbeat, both disconnections,
failover and the primary's return, reconnect back-off, every message a hub
may send, the TLS refusals (other CA, expired, self-signed, no client
certificate, TLS 1.2, a transport that ignores the configuration), queue
limits and allocation budgets (`TestAllocations`). `TestNodeAsDatalink`
runs the client and the server over two nodes of one scripted hub. The
hub function is tested the same way against scripted nodes and against
`sc.Node`s: forwarding, the duplicate VMAC and Device UUID rules, the
admission decision (refusal, panic, late answer), the TLS refusals, the
idle timeout, connection and queue limits, `Close`, and an allocation
budget (`TestHubAllocations`). The module `scws` has tests of its own
(`make test-scws`): real TLS and WebSocket on loopback, text and oversized
messages, refused subprotocols and certificates, a dial bounded by its
context, a bounded closing handshake, and a node connected through it; for
the `Listener`, the HTTP 400 for an upgrade without the subprotocol, the
1013 for a full accept queue, the handshake timeout and `Close`, and
`TestHubOverWebSocket`: the client discovers and reads the server over two
`sc.Node`s of an `sc.Hub`, all over TLS and WebSocket on loopback. `TestBACnetStackClientAgainstServer` (`make interop`)
runs a bacnet-interop image in client mode against the server in a Go
container on the image's network; it skips when the image has no client
mode, as the pinned release does today.

`internal/capture` reads recorded captures of physical devices
([testdata/captures](testdata/captures/README.md)). They run in the unit
tier, offline: `TestCorpus`, `TestCorpusReplay` and
`TestCorpusServerParity` over every committed capture, and on the golden
excerpts `internal/capture` compares every datagram
with Wireshark's decode and encodes it again, `client`'s
`TestCaptureReplay*` runs the client against the recorded answers (and with
segments lost, duplicated or swapped), `server`'s `TestCaptureServer*`
compares the server's answers with the devices', and the fuzz targets are
seeded with the recorded octets. `make captures-extended` downloads the two
captures over 50 MB and runs the corpus suites over them too.

`internal/leak` fails `client`, `server`, `bbmd`, `sc`, `internal/clock` and `e2e` when a test leaves a
goroutine behind; it compares goroutine stacks, so the failure names it.

The codecs and the capture reader convert 32-bit wire and file lengths to
`int`, so the suite also runs where `int` has 32 bits: the `test-386` job of
`fuzz-nightly.yml` runs `GOARCH=386 go test -count=1 ./...` every night, on
linux/amd64, which executes `386` binaries. The race detector does not exist
for `386`, so that run is without it. `GOOS=linux GOARCH=386 go vet ./...`
checks on any host that the packages and their tests compile for it.
`TestLengthFieldBounds` (`internal/capture/length_test.go`) is the table of
the pcap and pcapng length fields at the 32-bit boundary values
(`0x7FFFFFFF`, `0x80000000`, `0xFFFFFFF0`, `0xFFFFFFFF`).

## Lifecycle contract

The long-lived types and the rows of the organisation's contract matrix
(otfabric/engineering `standards/concurrency.md`). A row is covered by the
test named, or does not apply for the reason given, so that a missing test
and a row without meaning do not look the same. `bbmd.BBMD` starts no
goroutine and has no Close: no row applies to it.

| Row | `client.Client` | `client.Subscription`, event streams | `server.Server` | UDP transport (`bip`) |
|---|---|---|---|---|
| L1 Close twice | `TestCloseIdempotent` | `TestCOVTerminalClosedWithFullChannel` | `TestUDPServer` | `bip/udp_internal_test.go` |
| L2 Two goroutines close | `TestCloseFromTwoGoroutines` (`client`) | n/a: closed by its owner or by the Client | `TestCloseFromTwoGoroutines` | n/a: closed by its owner |
| L3 Close during a blocked read | `TestClientCloseDuringReadProperty`, `TestRequestDuringCloseReportsErrClosed`, `TestDiscoverObjectsClosedDuringWait` | closed with the Client (`Close` closes all subscriptions) | `TestCloseWhileHookWaits` (also: `IAm` after `Close` matches `ErrClosed`) | `TestUDPTransportRecvAfterClose` |
| L4 Close during a write | n/a for datagrams (no stream, no partial PDU); segmented send: `TestSegmentedSendClosedDuringWait` | n/a | n/a for datagrams; a segmented reply ends at `Close` (`TestSegmentedReplyDoesNotHoldWorker`) | n/a |
| L5 Close during a handshake | n/a: no association; foreign-device registration: `TestBVLCExchangeClosedAndInvalid` | n/a | n/a | n/a |
| L6 Cancel a pending request | `TestReadPropertyCancelDuringWait`, `TestReadPropertyContextCancelWrapsOutcomeUnknown`, `TestSegmentedSendCancelOutcomeUnknown`, `TestTxCompleteQuarantine` | n/a | the server's own requests: `TestCOVRenewalReleasesPendingNotification` | n/a |
| L7 Response after timeout, or not for this request | `TestTryAllocQuarantineAndExhausted`, `TestReadPropertyWrongSourceIgnoredThenTimeout` | n/a | `TestRequesterAnswers` (wrong source, unknown invoke ID), `TestRequesterAnswerForAnotherService`; a reused invoke ID: `server/invokeid_internal_test.go` | n/a |
| L8 Response after reconnect | n/a: connectionless; invoke-ID reuse is the quarantine of L7 | n/a | n/a | n/a |
| L9 Callback calls a public method | `TestEventHandlerCallsTheClient`: a handler that calls a method waiting for an answer is answered at once, on the handler queue and on `WithEventDispatcher` | n/a: no callback of its own (a channel); the client's diagnostic function closes it in `TestDiagnosticClosesSubscriptionOnDrop` | `TestHookCallsServerMethods`; table changes under an object's lock: `TestDeviceTableChangeDuringEventEvaluation`, `TestDeviceRenameDuringTableRead` (`server/object`) | n/a: no callback |
| L10 Callback calls Close | `TestCloseFromCallback` (event, Who-Am-I and unsubscribed COV handlers, the dispatcher's handler, the `Authorizer`, the observer, the diagnostic function), `TestNoCallbackAfterCloseOnItsGoroutine` | n/a: no callback of its own | `TestCloseFromApplicationCode` (worker, receive loop, housekeeping, event and notification goroutines), `TestCloseFromTwoHooks` | n/a |
| L11 Slow callback | `TestEventDispatcherOverflowDropNewest`, `TestCOVSendGapAndTerminalWithFullQueue` | the same | `TestSlowHookHoldsOnlyItsWorker`, `TestSegmentedReplyDoesNotHoldWorker`; a slow `Poll` delays only its own object (`TestBlockedPollDelaysOnlyItsObject`), an object only the requests about it (`TestBlockedObjectLeavesOtherPeersServed`) | n/a |
| L12 Queue at capacity | the tests of L11, `TestCOVTerminalClosedWithFullChannel` | the same | `TestSlowHookHoldsOnlyItsWorker` (worker queue), `TestReassemblyLimits`, `TestCOVReferenceBounds`, `TestActiveCOVSubscriptionsBounded`, `TestConfirmedNotificationsPerDestination`, `TestAddressCacheFullMakesRoom`, `TestRouteTableFullMakesRoom`, `TestRecipientLimits*` | n/a |
| L13 Concurrent sessions | `TestConcurrentRequests` (e2e), `TestChaosConcurrentRequests` | the same | `TestChaosServer` | n/a |
| L14 Failure during construction | `TestNewRejectsInvalidOptions` | n/a | `TestOptionsValidation`, `TestUDPServer` (address that cannot be bound) | `bip/udp_internal_test.go` |
| L15 Shutdown(ctx) | n/a: no graceful shutdown; `Close` bounds its wait for callbacks (`WithCloseTimeout`): `TestCloseAbandonsCallbackThatDoesNotReturn`, `TestCloseDrainsTheDispatcherWithinTheBound` | n/a | n/a: no graceful shutdown; `Close` bounds its wait for the application's code (`WithCloseTimeout`): `TestCloseAbandonsApplicationCode` | n/a |
| L16 Close racing reconnect | n/a: no reconnect; foreign-device renewal stops at `Close` | n/a | n/a | n/a |

Application code that does not return normally is a contract of its own
for the server: `TestApplicationCodeThatDoesNotReturnNormally`,
`TestCOVNotificationGoesOnAfterObjectFailure`,
`TestDiagnosticSinksThatDoNotReturnNormally`.

The BACnet/SC node and hub function (`sc/close_reentry_test.go`; the
tests of `sc` run in `testing/synctest` bubbles):

| Row | `sc.Node` | `sc.Hub` |
|---|---|---|
| L1 Close twice | `TestNodeCloseFromApplicationCode` (a second `Close`) | `TestHubCloseFromApplicationCode` (a second `Close`) |
| L2 Two goroutines close | `TestNodeAndHubCloseFromTwoGoroutines` | the same |
| L3 Close while a callback holds a goroutine | `TestNodeCloseJoinsTheReader`: `Close` joins the reader, heartbeat and writer; no goroutine of the node is left | `TestHubCloseJoinsTheReader`: the same for the accept loop and each connection's serve goroutine, reader, idle timer and writer |
| L10 Callback calls Close (C4) | `TestNodeCloseFromApplicationCode`: the observer on the hub connector (refused, admitted) and on the reader, the `Dialer` | `TestHubCloseFromApplicationCode`: `Admit` and the observer on a serve goroutine, the observer on the accept loop |
| Nothing started once Close began | `TestNothingStartedAfterClose` (writer, replaced failover connection) | `TestNothingStartedAfterClose` (serve goroutine, replaced connection) |
| Close while application code does not return | `TestNodeCloseAbandonsTheObserver` (reader, connector), `TestNodeCloseAbandonsTheDialer`, `TestNodeCloseAbandonsRevoked`: `Close` returns after `DisconnectWait` plus `CloseTimeout`, the code is counted by `Abandoned` until it returns, no goroutine of the node is left but the callback's own; `TestNothingDoneAfterAbandonment` | `TestHubCloseAbandonsAdmit`, `TestHubCloseAbandonsTheObserver` (reader, accept loop), `TestHubCloseAbandonsRevoked`: the same for the hub; `TestCloseTimeoutConfig` |

## Callback regression evidence

Rows C1 to C12 of the organisation's callback regression evidence
(otfabric/engineering `standards/concurrency.md`, policy 1.11).

| Row | Test |
|---|---|
| C1 Callback blocks indefinitely | `TestGetRunsWithoutTheObjectLock` (`server/object`): while an application `Property.Get` is held, the object's other properties are read and written and its `Update` runs; `TestHeldLinkDecisionLeavesOtherPeersServed` (`server`): while the `Authorizer` of a BVLC function or a network layer message, or the route decision, is held, a client's ReadProperty is answered; `TestSlowBBMDLeavesOtherSourcesServed`, `TestStuckBBMDCallCostsItsSourceOnly`, `TestStuckLocalBroadcast`, `TestRouterQuestionLeavesTheReceiveLoop` (`server`): an application's BBMD that is slow or does not return delays another source until its bound at most, costs its own source only, and never holds the receive loop; `TestObserverDoesNotHoldTheReceiveLoop`, `TestDiagnosticFunctionDoesNotHoldTheReceiveLoop`, `TestLogHandlerDoesNotHoldTheReceiveLoop`, `TestObserverDoesNotHoldTheLinkGoroutine`, `TestObserverDoesNotHoldAWorker`, `TestBBMDObserveDoesNotHoldTheLinkGoroutine` (`server`): with the observer, the diagnostic function, the log handler or a BBMD's `Observe` held, the server goes on answering; `TestBlockedPollDelaysOnlyItsObject`, `TestBlockedEvaluationDelaysOnlyItsObject`, `TestAlarmOnTimeWithManyEvaluatedObjects`, `TestTimeKeptWithABlockedPoll`, `TestTimeKeptWithManyPolledObjects`, `TestExpiredSubscriptionFreedWhilePollHeld`, `TestStaleReassembliesFreedWhilePollHeld`, `TestExpiryOnTimeWithSlowObjects` (`server`): a `Poll` that is slow or does not return delays only its own object, and expiry and event time delays keep their time; `TestNoApplicationCodeOnTheReceiveLoop` (`client`); `TestNodeObserverDoesNotHoldTheConnection`, `TestHubObserverDoesNotHoldAccepting`, `TestHubAdmitBoundedByConnectWait` (`sc`); `TestBlockedObjectLeavesOtherPeersServed`, `TestBlockedPropertyFunctionLeavesOtherPeersServed`, `TestReadPropertyMultipleWithBlockedObject`, `TestDeleteObjectWithBlockedNotifierRemoval`, `TestWhoHasWithBlockedName`, `TestCOVGoesOnBesideABlockedObject` (`server`): each method of an application's object and each `Property` function, held for more sources than there are workers, is answered at its deadline, and other requests and notifications go on; `TestRecipientListGetRunsWithoutTheLock`, `TestBlockedChangeNotifierHoldsNothing` (`server`), `TestObserveIsQueued` (`server/object`) |
| C2 Callback re-enters the API that called it | `TestRenameFromANotifier` (`server/object`): a notifier of `Device.Observe` renames the object whose rename it is told about; `TestDiagnosticClosesSubscriptionOnDrop` (`client`): the diagnostic function of a dropped COV notification closes the subscription; the drop is reported after the subscription's lock is released (also `TestCOVDropAtAFullChannelIsReported`); `TestSetFunctionsThatWriteEachOther` (`server/object`): two application `Set` functions that write each other's objects, run at the same time, both return, the inner writes refused with `ErrBusy`; `TestObserveIsQueued` (`server/object`): a function of `Device.Observe` locks the object that changed |
| C3 Callback calls another API of the library | `TestSetFunctionsThatWriteEachOther` (`server/object`), as above; `TestRefusedWriteDoesNotTakeTheObjectLock`: a write of an unknown or read-only property is refused while the object's lock is held |
| C4 Callback calls Close | `TestCloseFromCallback`, `TestNoCallbackAfterCloseOnItsGoroutine` (`client`): `Close` from each callback returns, and nothing more is started on that callback's goroutine; `TestDiagnosticClosesClientOnDrop` (`client`): the diagnostic function of a COV drop or an event dispatcher overflow starts `Client.Close`, which reaches the transport; `TestCloseFromApplicationCode` (`server`); the `sc` rows above |
| C5 Every execution reservation is occupied | `TestOneSourceRunsItsShareOfTheWorkers`, `TestOtherSourcesRunBesideABurst` (`server`): one source's bursts find the workers idle, and run on one of them; other sources' writes run on the rest and are acknowledged within their deadline. `TestWorkersServeEachSource`, `TestLinkGoroutineServesEachSource` (`server`): one source whose hooks or decisions take a second each, within their deadline, holds every worker or its whole share of the link goroutine's queue, and another source is still answered within 1.5 s and 2 s (`TestFairQueueTurns`, `TestFairQueueFewestRunningFirst`, `TestFairQueueShareAndLimit`); `TestListenerOpeningBound` (`scws`): with `MaxHandshakes` connections held in the TLS configuration's callback, one more is closed at once and counted; `TestListenerOneAddressLeavesOpeningsForOthers`, `TestOneSourceCappedAtItsShare`, `TestEightSourcesFillTheOpenings` (`scws`): one source (an IPv4 address, or several addresses of one IPv6 /64) holds only its share of the openings, a node of another source connects, and it takes 8 sources to hold every opening; `TestOpeningOverdue`, `TestListenerOpeningBoundedWithACallbackThatBlocks` (`scws`): connections whose `GetCertificate` does not return give their places back at `HandshakeTimeout`, their goroutines keep their source's share, at most `MaxHandshakes` of them hold no place, and past that a connection keeps its place, so that at most twice `MaxHandshakes` goroutines are in their opening; `TestOverdueOpeningsBoundedInTotal` (`scws`): the same with goroutines that never end, from more sources than it takes to fill `MaxHandshakes`; `TestLinkQueueFullRefusesAtOnce` (`server`): with the link goroutine held and its queue full, a BVLC function is answered with its NAK at once, a broadcast, a network layer message and a route are dropped, each a `FactLimit` with `ErrLinkBusy`; `TestLinkShareBoundsOneSource`, `TestLinkShareLeavesOtherSourcesServed`, `TestLinkShareEightSourcesFillTheQueue` (`server`): one source, from any port, holds at most 8 of the queue's places, its next work is refused at once and counted, other sources are still queued and served, and it takes 8 sources to fill the queue; `TestObservationsDroppedWhenTheQueueIsFull`, `TestLostBeforeInDiagnosticsAndLog`, `TestBBMDFactsShareTheFactQueue`, `TestPasswordCheckWithAFullQueue`, `TestPasswordCheckWithoutItsFactFails` (`server`), `TestLaneReservedPlaces` (`internal/lane`), `TestHandlerQueueDropsAndCounts`, `TestObservationQueueDropsAndCounts`, `TestAuthorizerQueueBound` (`client`), `TestObserverDropsAndCounts` (`sc`), `TestLaneDeliversInOrderAndCountsWhatItDrops` (`internal/lane`): a full queue drops, counts and says so in the next entry (`LostBefore`); `TestAfterCreateThatBlocks` (`server`): with the `AfterCreate` hook held and its queue full, requests, password checks and other hooks go on without a delay; `TestHubDropsOverSendQueueBytes`, `TestHubQueueMemory` (`sc`): a node that stops reading gets what its queue holds in octets, another gets everything, and full queues hold what the bound says; `TestForeignDevicesPerAddress` (`bbmd`): a renewal takes no place, deletion and expiry give one back; `TestListenerHeaderLimit` (`scws`) |
| C6 Timeouts repeat under sustained load | `TestBlockedObjectLeavesOtherPeersServed`, `TestObjectCallLimits`, `TestOverrunsBounded` (`server`), `TestDecisionBoundedByItsDeadline` (`client`): while a call is past its deadline the same is not asked again, the calls left running are bounded, and once they returned the service is back; `TestListenerOpeningsAfterHandshakeTimeouts` (`scws`): openings that end at the handshake timeout give their place back; `TestListenerOpeningBoundedWithACallbackThatBlocks` (`scws`): also while their callback does not return; `TestUpgradeAfterTheHandshakeTimeout` (`scws`): an upgrade whose connection the timeout closed is not queued |
| C7 Result after its deadline or Close | `TestHookBoundedByTheRequestDeadline`, `TestDecisionBoundedByItsDeadline`, `TestUnconfirmedHookBounded` (`server`): a hook or decision that ignores its context frees its worker at the request's deadline, refuses, is counted until it returns, and its source's requests are refused without one meanwhile; `TestOverrunsBounded`: at most 64 such calls are left running; `TestLateHookAllowAfterDeadline`, `TestLateHookAllowAfterClose`, `TestLateHookAllowScheduleWrite` (`server`): nothing applied, a `transaction` diagnostic; `TestQueuedRequestDeadlineFromArrival`: the deadline counts from arrival, a request whose APDU timeout passed in the queue is dropped; `TestAuthorizerLateAllow`; `TestDecisionDeadlineRunsFromArrival` (`client`): the `Authorizer`'s deadline counts from the indication's arrival; `TestLateFactoryAddsNothing`, `TestLateScheduleWriteIsNotApplied` (`server`), `TestCreateContextEnded`, `TestPollDiscardsALateSample`, `TestPollGivesUpALateSample`, `TestSchedulePollEndedDuringEvaluation` (`server/object`): an object, a write, a sample and a value that come after the bound are not used; `TestCOVAfterAnOverrun`, `TestCOVInitialAfterAnOverrun`, `TestCOVRetriesBackOff`, `TestUnansweredIsTheBoundsDecision`, `TestTrendLogOfASlowSource`, `TestLateAcknowledgmentIsNotified`, `TestCreateObjectRollbackWithABlockedObject`, `TestLateScheduleKeepsToTheListNow` (`server`): no change is lost with the late result, a create that failed leaves no object, and a reference removed meanwhile is not written |
| C8 Observer blocks during a state change | `TestConnectionWhileTheObserverIsHeld` (`sc`): with the observer held, the admitted hub connection is committed and readable (`Node.Connection`); `TestNodeObserverDoesNotHoldTheConnection`, `TestHubObserverDoesNotHoldAccepting` (`sc`), `TestObserverDoesNotHoldTheLinkGoroutine`, `TestBBMDObserveDoesNotHoldTheLinkGoroutine` (`server`): registrations and connections go on while the observer is held, and its facts arrive in order with `LostBefore` for what was dropped; `TestAuthorizerPayloadIsACopy` (`server`, `client`), `TestCallbacksGetTheirOwnCertificate` (`sc`): a callback that changes its argument changes no committed state; `TestFactsBesideABlockedDiagnosticConsumer` (`server`), `TestObservationQueueDropsAndCounts` (`client`): a blocked diagnostic consumer delays no fact |
| C9 A store commits and then fails | n/a: the library calls no store. An application's `Set` that returns after its deadline is the nearest case: the requester gets an error, the documents say that the outcome is open (ERRORS.md), and the object is not called again for that source until it returned (`TestBlockedPropertyFunctionLeavesOtherPeersServed`) |
| C10 Panic or Goexit | `TestBBMDMessageGetsOneAnswer` (`server`): a BBMD that panics, before or after it answered, leaves the message with one answer; `TestApplicationCodeThatDoesNotReturnNormally`, `TestApplicationGoexitKeepsServer` (`server`), `TestPanicValueDescribedWithoutApplicationCode` (`server`): the value a hook panics with is described without calling its methods, and the worker serves the next request (`TestDescribe`, `internal/guard`), `TestSetThatDoesNotReturnLeavesTheObjectWritable` (`server/object`), `TestApplicationCallbacksCannotStopTheClient` (`client`), `TestObserverRobust` (`sc`); `TestHubRevokedThatDoesNotReturnRefuses`, `TestNodeRevokedThatDoesNotReturnRefuses` (`sc`): a `Revoked` that panics or calls `runtime.Goexit` refuses the connection; `TestFailedChangeNotifierIsReported` (`server`), `TestObserveFailureAndCancel` (`server/object`) |
| C11 Shutdown while a callback is abandoned | `TestCloseAbandonsApplicationCode` (`server`): a hook, a property `Get` and `Set`, the `Authorizer`, the observer and the diagnostic function on a worker, a `Poller` on housekeeping, `EvaluateEvents` on the event goroutine and an object read for a COV notification, none of which returns: `Close` returns after `WithCloseTimeout`, `Abandoned` counts the code until it returns, nothing is sent or applied afterwards, and no goroutine of the server is left; `TestNoApplicationCodeAfterAbandonment`; `TestPropertyFunctionsNotCalledOnceTheContextEnded`, `TestScheduleWriteNotMadeOnceTheContextEnded`, `TestTrendLogSourceNotReadOnceTheContextEnded` (`server/object`); `TestCloseAbandonsCallbackThatDoesNotReturn`, `TestCloseDrainsTheDispatcherWithinTheBound`, `TestNothingStartedOnceCloseBegan` (`client`); the `sc` rows above; `TestGroupWaitForAbandons`, `TestGroupCallInline`, `TestGroupCallAbandonedAfterReturn` (`internal/group`); `TestHubCloseAbandonsOpenings` (`scws`): `Hub.Close` returns after the listener's `CloseTimeout` with the openings held in the TLS callback counted as abandoned; released, they reach nothing and no goroutine is left; `TestCloseDeliversWhatIsQueued`, `TestCloseBoundsTheDelivery` (`server`), `TestCloseDiscardsUndecidedIndications`, `TestCloseDrainsTheHandlerQueueWithinTheBound` (`client`), `TestCloseDeliversObservedFacts` (`sc`), `TestGroupWaitForTail`, `TestGroupCallWithin` (`internal/group`); `TestCloseBoundsTheTransportsClose` (`server`, `client`), `TestCloseFromTheTransportsClose` (`server`), `TestHubCloseBoundsTheAcceptorsClose` (`sc`), `TestGroupRelease` (`internal/group`): a transport's or acceptor's `Close` that does not return is abandoned at the bound |
| C12 No callback configured | `TestUnsetPathAllocations`, `TestRouteLearningAllocations`, `TestNoLinkGoroutineWithoutDecisions` (`server`), `sc/fuzz_test.go`, `sc/hub_fuzz_test.go`; `TestNoDeliveryGoroutineWithoutObservers` (`server`), `TestObserverWithoutDelivery` (`sc`) |

## Fact delivery evidence

The bounded delivery of security-relevant facts (OBS-R03):

| Stage | Test |
|---|---|
| Admission | `TestFactsBesideABlockedDiagnosticConsumer` (`server`), `TestObservationQueueDropsAndCounts` (`client`): diagnostics take no place of a fact; `TestPasswordCheckWithAFullQueue`, `TestLaneReservedPlaces`: `FactPassword` has places of its own; `TestConnectionFactsKeepTheirPlaces` (`sc`), `TestLaneSubmitWithin`: repeated facts leave places to those about connections |
| Saturation | `TestDiagnosticsBesideABlockedObserver` (`server`), `TestFactQueueDropsAndCounts` (`client`), `TestObserverDropsAndCounts` (`sc`): what does not fit is dropped, counted apart from diagnostics and announced by `LostBefore`; `TestPasswordCheckWithoutItsFactFails`, `TestPasswordFactsOfEightSourcesTakeEveryPlace`: a password check without its fact fails, and 8 sources take every place |
| Delivery | `TestFactsBesideABlockedDiagnosticConsumer` (`server`), `TestLaneDeliversInOrderAndCountsWhatItDrops`: in order, while the diagnostic function or the log handler does not return |
| Shutdown | `TestFactsBesideABlockedDiagnosticConsumer`, `TestCloseBoundsTheDelivery` (`server`), `TestFactQueueDropsAndCounts` (`client`), `TestCloseDeliversObservedFacts` (`sc`): `Close` delivers the queued facts within its bound and counts the rest |

## Waiting in tests

A test waits for an event, never for an amount of time.

- The `server` tests on the virtual transport run in a `testing/synctest`
  bubble (`inBubble` in `server/harness_internal_test.go`): the server, its
  timers and the test share a virtual clock. "The server has done all it
  will do" is `idle()` (`synctest.Wait`), "nothing is sent" is
  `h.silent(d)`, and a `time.Sleep` in such a test moves the bubble's clock,
  it does not wait. The bubble ends only when every goroutine the server
  started has ended, which is the leak check of these tests.
- `harness.next` waits for the transport to record a packet
  (`virtual.Transport.Sent`), in and outside a bubble.
- `-count=30 -cpu=1,8` over these tests passes; that is the check to repeat
  after a change to them.

Left with sleeps as synchronisation, to be converted the same way:

| Where | What | Why not yet |
|---|---|---|
| `server/bbmd_peer_test.go` (2 tests) | sleeps before asserting what two linked servers sent | no harness: two servers and their own outbox polling |
| `server/capture_test.go` (2 tests and the replay helper) | polls the outbox with 1 ms sleeps | replays recorded traffic with its own pacing |
| `server/chaos_internal_test.go` | sleeps between injected changes and in the router loop | pacing of the load, not a wait for a result |
| `client` (110 `time.Sleep` in 42 files, among them `client/segmentation_test.go`) | sleeps after injecting a frame, polling loops | the client tests have no bubble harness yet; the client's injected clock (`internal/clock`) and the virtual transport are what one would be built on |
| `e2e` (2) | polling loops over loopback UDP | real sockets: a goroutine in a socket call never counts as blocked in a bubble |

## Prerequisites and their switches

| Variable | Effect |
|---|---|
| `BACNET_INTEROP_ROOT` | `bacnet-interop` checkout; default is a sibling directory |
| `BACNET_INTEROP_REQUIRED` | A missing image, fixture or Docker fails instead of skipping. Set by `make interop-required`, `make interop-pinned` and CI |
| `BACNET_INTEROP_SKIP` | Skips all peer tests |
| `BACNET_STACK_SC_IMAGE` | The BACnet/SC peer image of `scws/interop`; default `bacnet-interop-bacnet-stack-sc:local`, `none` skips |
| `BACNET_SC_INTEROP_RESULTS` | `scws/interop` writes its results (interop-result-v1) to this file |
| `BACNET_DISSECTOR_REQUIRED` | A missing `tshark` fails instead of skipping. Set by `make dissector` |
| `BACNET_SERVER_FRAMES_DIR` | The server e2e tests write every datagram the server sends to this directory, one hex file per test. Set by the server dissector test |
| `BACNET_CHAOS_SEED`, `BACNET_CHAOS_SCALE` | Pin the chaos seed and set its load |

[interop/doc.go](interop/doc.go) lists the image variables. Tests that need a
UDP socket, a broadcast-capable interface or an IPv4 loopback skip without one
(`client/*_extra_test.go`); no switch turns those skips into failures.

## Coverage policy

The gate is 90%, in `make coverage` (`COVERAGE_MIN`) and in `ci.yml`
(`coverage-min`), and 85% per package in `make coverage-pkg-check`
(`COVER_PKG_MIN`), run by the same CI job. The gate's packages exclude:

| Excluded | Why |
|---|---|
| `examples/` | Example programs, not library code |
| `interop` | Runs only with Docker and the peers |
| `e2e`, `internal/leak` | Tests and a test helper |
| `internal/fixtures` | Test loader. Its `Root()` depends on the environment; its corpus tests still run and cover the codecs and client |

`make coverage` runs the tests of every package except `examples/` and
`interop`. Without a `bacnet-interop` checkout the fixture corpus skips, so
the local number can fall below what CI measures.

Codecov receives the coverage of `ci.yml`'s `coverpkg`, the same packages
as the gate's (`make coverpkg-check`, part of `make check`, compares the
two).

## Fuzzing

Targets are discovered with `go test -list` in the packages of `FUZZ_PKGS`.
`FuzzDecodeAcknowledgements` and `FuzzDecodeRequests`
(`service/codec_fuzz_test.go`) run every decoder of a whole service message
through the same invariants: the result does not change when the input
buffer does, the result encodes, and the encoding decodes and encodes to the
same octets again. Two exceptions are left, marked `stricter` in the table
with the reason: a COV notification without values and an
Add/RemoveListElement with an empty list decode, pending a decision on
refusing them, and their encoders do not write them; for these two the
check ends when a decoded value does not encode. `TestCodecTables` fails
when an exported payload decoder has no line, and
`TestDecodersAtElementLimit` runs each decoder at and one past the element
limit with an allocation budget.

A crash found by `make fuzz` is written to
`<package>/testdata/fuzz/<Target>/`; the nightly job uploads corpus and
crashers as an artifact. To promote one: copy the file there if it came from
the artifact, fix the decoder, and commit the file, so that `go test` replays
it.

The nightly matrix is discovered the same way. The `discover` job of
`fuzz-nightly.yml` runs `make fuzz-list`, which prints one
`<package> <target>` line per Fuzz function in the packages of `FUZZ_PKGS`,
and the fuzz job runs one matrix entry per line for 5 minutes. A new target
in one of those packages needs no change to the workflow; a target in
another package needs that package in `FUZZ_PKGS`. The job fails when the
list is empty or when two packages use the same target name, which names the
job and its artifact.

The nightly job runs on Go 1.27, not on the `go.mod` minimum. Go 1.26 can
end a fuzz run whose `-fuzztime` has expired with `context deadline exceeded`
and no failing input ([go.dev/issue/75804](https://go.dev/issue/75804)). Such
a failure records nothing to promote. A failure with a crasher file always
has one.

## When CI runs

| Event | Workflow | What runs |
|---|---|---|
| Pull request | `pr.yml` | `docs.yml` (docsync, otfabric-policy) always; `ci.yml`, `interop.yml` unless every changed file is documentation; then `OT Fabric Required Checks` |
| Push to a branch | none | nothing; dispatch `ci.yml`, `interop.yml` to test a branch without a pull request |
| Push to `main` | `docs.yml` | the light checks; the merged commit was tested as the pull request's merge commit |
| Schedule | `fuzz-nightly.yml` | on `main`: every fuzz target for 5 minutes, and the tests as a 32-bit binary (`GOARCH=386`) |
| Release | `release.yml` | the release workflow tests the release commit again, and builds, vets and tests the direct dependants (bacnetctl and bacnet-interop `own/go-bacnet`) against it before the tag is created |

Documentation means an added or modified `*.md` file outside `.github/`, `testdata/` and `vendor/`, other than `AGENTS.md` and `CLAUDE.md`. A deleted or renamed document, or any other file, runs everything. `OT Fabric Required Checks` fails unless every job that applies succeeded; its summary lists them.

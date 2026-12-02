//go:build interop

// SPDX-License-Identifier: MIT

package interop

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/otfabric/go-bacnet"
	"github.com/otfabric/go-bacnet/client"
	"github.com/otfabric/go-bacnet/internal/bvlcsc"
	"github.com/otfabric/go-bacnet/sc"
	"github.com/otfabric/go-bacnet/scws"
	bacserver "github.com/otfabric/go-bacnet/server"
	"github.com/otfabric/go-bacnet/server/object"
)

const (
	defaultSCImage = "bacnet-interop-bacnet-stack-sc:local"
	// readyTimeout bounds the wait for an image's ready event; the
	// adapter itself gives up after 60 s.
	readyTimeout = 70 * time.Second
	// peerName is the implementation name of the image in the results.
	peerName = "bacnet-stack-sc"
	ownName  = "go-bacnet"
	// hostAlias is how a container reaches this process.
	hostAlias = "host.docker.internal"
)

func interopRequired() bool {
	return os.Getenv("BACNET_INTEROP_REQUIRED") != "" || os.Getenv("CI") != ""
}

// failOrSkip skips a test whose prerequisite is missing, or fails it when
// the run requires every prerequisite.
func failOrSkip(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	if interopRequired() {
		t.Fatal(msg)
	}
	t.Skip(msg)
}

// --- the fixture -----------------------------------------------------------

// topology is fixtures/topology/topology-sc-v1.json of bacnet-interop.
type topology struct {
	Fixture string `json:"fixture"`
	Port    int    `json:"port"`
	Roles   struct {
		Hub struct {
			DeviceInstance uint32 `json:"device_instance"`
		} `json:"hub"`
		Device struct {
			DeviceInstance uint32 `json:"device_instance"`
			ObjectName     string `json:"object_name"`
		} `json:"device"`
	} `json:"roles"`
	Scenarios []struct {
		ID string `json:"id"`
	} `json:"scenarios"`
}

func interopRoot() string {
	if r := os.Getenv("BACNET_INTEROP_ROOT"); r != "" {
		return r
	}
	return filepath.Join("..", "..", "..", "bacnet-interop")
}

func loadTopology(t *testing.T) topology {
	t.Helper()
	p := filepath.Join(interopRoot(), "fixtures", "topology", "topology-sc-v1.json")
	b, err := os.ReadFile(p)
	if err != nil {
		failOrSkip(t, "topology-sc-v1.json not found (%v); set BACNET_INTEROP_ROOT", err)
	}
	var top topology
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	if top.Fixture != "topology-sc-v1" || top.Port == 0 || top.Roles.Device.DeviceInstance == 0 {
		t.Fatalf("%s: unexpected fixture %+v", p, top)
	}
	return top
}

// --- Docker ----------------------------------------------------------------

var dockerOnce struct {
	sync.Once
	err error
}

func scImage(t *testing.T) string {
	t.Helper()
	img := os.Getenv("BACNET_STACK_SC_IMAGE")
	if img == "" {
		img = defaultSCImage
	}
	if img == "none" {
		failOrSkip(t, "BACNET_STACK_SC_IMAGE=none")
	}
	dockerOnce.Do(func() {
		if _, err := exec.LookPath("docker"); err != nil {
			dockerOnce.err = err
			return
		}
		dockerOnce.err = exec.Command("docker", "info").Run()
	})
	if dockerOnce.err != nil {
		failOrSkip(t, "docker not available: %v", dockerOnce.err)
	}
	if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
		failOrSkip(t, "image %s not present (make -C bacnet-interop build-bacnet-stack-sc, or make interop-sc-pinned)", img)
	}
	return img
}

var containerSeq atomic.Int64

func dockerName(t *testing.T, role string) string {
	n := fmt.Sprintf("go-bacnet-sc-%d-%d-%s-%s", os.Getpid(), containerSeq.Add(1), role, t.Name())
	return strings.NewReplacer("/", "_", " ", "_", "(", "", ")", "").Replace(n)
}

func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// network creates a Docker network for one test.
func network(t *testing.T) string {
	t.Helper()
	name := dockerName(t, "net")
	if out, err := docker("network", "create", name); err != nil {
		t.Fatalf("docker network create: %v: %s", err, out)
	}
	t.Cleanup(func() { _, _ = docker("network", "rm", name) })
	return name
}

// readyEvent is the adapter's ready line (bacnet-interop
// adapters/bacnet-stack-sc/README.md, container contract 1.2).
type readyEvent struct {
	Event          string `json:"event"`
	Adapter        string `json:"adapter"`
	Version        string `json:"version"`
	Fixture        string `json:"fixture"`
	Role           string `json:"role"`
	PeerVersion    string `json:"peer_version"`
	LWSVersion     string `json:"libwebsockets_version"`
	Address        string `json:"address"`
	Hub            string `json:"hub"`
	DeviceInstance uint32 `json:"device_instance"`
}

// peer is one container of the image.
type peer struct {
	t     *testing.T
	name  string
	ready readyEvent
	// port is the host port its TCP 4443 is published on (hub role).
	port int
}

type peerRun struct {
	role  string // hub or device
	certs string // the directory mounted at /certs
	// network and alias attach the container to a test network.
	network, alias string
	// publish publishes TCP 4443 on 127.0.0.1:port (hub role).
	publish int
	// hubURI is BACNET_SC_PRIMARY_HUB_URI (device role).
	hubURI string
	// awaitReady fails the test when no ready event comes; otherwise the
	// caller waits itself.
	awaitReady bool
}

func startPeer(t *testing.T, image string, r peerRun) *peer {
	t.Helper()
	p := &peer{t: t, name: dockerName(t, r.role), port: r.publish}
	args := []string{"run", "-d", "--name", p.name,
		"--add-host", hostAlias + ":host-gateway",
		"-v", r.certs + ":/certs:ro"}
	if r.network != "" {
		args = append(args, "--network", r.network)
		if r.alias != "" {
			args = append(args, "--network-alias", r.alias)
		}
	}
	if r.publish != 0 {
		args = append(args, "-p", fmt.Sprintf("127.0.0.1:%d:4443", r.publish))
	}
	if r.hubURI != "" {
		args = append(args, "-e", "BACNET_SC_PRIMARY_HUB_URI="+r.hubURI)
	}
	args = append(args, image, r.role)
	if out, err := docker(args...); err != nil {
		t.Fatalf("docker run: %v: %s", err, out)
	}
	t.Cleanup(func() {
		if t.Failed() {
			p.dumpLogs()
		}
		_, _ = docker("rm", "-f", p.name)
	})
	if r.awaitReady {
		ev, err := p.waitReady(1, readyTimeout)
		if err != nil {
			t.Fatalf("%s %s: %v", image, r.role, err)
		}
		p.ready = ev
		if ev.Adapter != peerName || ev.Role != r.role || ev.Fixture != "topology-sc-v1" || !strings.HasPrefix(ev.PeerVersion, "bacnet-stack-") {
			t.Fatalf("ready event %+v", ev)
		}
		recordPeer(image, ev)
	}
	return p
}

// waitReady waits for the n-th ready event (a restarted container writes
// one more).
func (p *peer) waitReady(n int, d time.Duration) (readyEvent, error) {
	deadline := time.Now().Add(d)
	for {
		events := p.readyEvents()
		if len(events) >= n {
			return events[n-1], nil
		}
		if time.Now().After(deadline) {
			return readyEvent{}, fmt.Errorf("no ready event %d within %v", n, d)
		}
		if out, _ := docker("inspect", "-f", "{{.State.Running}}", p.name); out != "true" && !p.restarting() {
			return readyEvent{}, fmt.Errorf("container exited before ready event %d", n)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (p *peer) restarting() bool {
	out, _ := docker("inspect", "-f", "{{.State.Restarting}}", p.name)
	return out == "true"
}

func (p *peer) readyEvents() []readyEvent {
	// The ready event is the adapter's only stdout; diagnostics go to
	// stderr.
	out, err := exec.Command("docker", "logs", p.name).Output()
	if err != nil {
		return nil
	}
	var events []readyEvent
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"event":"ready"`)) {
			continue
		}
		var ev readyEvent
		if json.Unmarshal(line, &ev) == nil {
			events = append(events, ev)
		}
	}
	return events
}

func (p *peer) restart() {
	p.t.Helper()
	if out, err := docker("restart", "-t", "1", p.name); err != nil {
		p.t.Fatalf("docker restart: %v: %s", err, out)
	}
}

func (p *peer) dumpLogs() {
	out, _ := docker("logs", "--tail", "40", p.name)
	p.t.Logf("--- %s (last 40 lines)\n%s", p.name, out)
}

// freePort returns a TCP port free on all addresses of this host.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// --- certificates ----------------------------------------------------------

// issuer is a CA certificate with its key.
type issuer struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

var serial atomic.Int64

func newIssuer(t *testing.T, name string) *issuer {
	t.Helper()
	return issue(t, name, nil, nil, true, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour))
}

// issue creates a P-256 certificate signed by parent (self-signed when
// nil), the profile of AB.7.4 as 135-2020cd amends it (ecdsa_secp256r1_sha256).
func issue(t *testing.T, name string, sans []string, parent *issuer, ca bool, notBefore, notAfter time.Time) *issuer {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial.Add(1)),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if ca {
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
		tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature
		tmpl.ExtKeyUsage = nil
	}
	for _, s := range sans {
		if ip := net.ParseIP(s); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else {
			tmpl.DNSNames = append(tmpl.DNSNames, s)
		}
	}
	signer, signKey := tmpl, key
	if parent != nil {
		signer, signKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &issuer{cert: cert, key: key}
}

// identity is the operational certificate of one peer and the CA it
// trusts, as files for a container and as a *tls.Config for go-bacnet.
type identity struct {
	dir   string
	tls   *tls.Config
	trust *x509.Certificate // the issuer certificate (sc.VerifyOptions.Issuers)
}

// newIdentity issues an operational certificate for name, signed by
// signer, and a CA store holding trust only.
func newIdentity(t *testing.T, name string, signer, trust *issuer, sans ...string) identity {
	t.Helper()
	return newIdentityValidity(t, name, signer, trust, time.Now().Add(-time.Hour), time.Now().Add(24*time.Hour), sans...)
}

// newIdentityValidity is newIdentity with the certificate's validity
// period.
func newIdentityValidity(t *testing.T, name string, signer, trust *issuer, notBefore, notAfter time.Time, sans ...string) identity {
	t.Helper()
	leaf := issue(t, name, sans, signer, false, notBefore, notAfter)
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// The image runs as uid 10001: the directory and files must be
	// readable by anyone (these are throwaway test keys).
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leaf.key)
	if err != nil {
		t.Fatal(err)
	}
	for file, block := range map[string]*pem.Block{
		"ca.pem":   {Type: "CERTIFICATE", Bytes: trust.cert.Raw},
		"cert.pem": {Type: "CERTIFICATE", Bytes: leaf.cert.Raw},
		"key.pem":  {Type: "PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(filepath.Join(dir, file), pem.EncodeToMemory(block), 0o644); err != nil { //nolint:gosec // G306: throwaway test key read by the container's user
			t.Fatal(err)
		}
	}
	pool := x509.NewCertPool()
	pool.AddCert(trust.cert)
	return identity{dir: dir, trust: trust.cert, tls: &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{leaf.cert.Raw}, PrivateKey: leaf.key, Leaf: leaf.cert}},
		RootCAs:      pool,
	}}
}

// pki is the site CA of one test, a second CA nobody trusts, and the
// identities issued from them.
type pki struct {
	site, other *issuer
}

func newPKI(t *testing.T) pki {
	return pki{site: newIssuer(t, "site CA"), other: newIssuer(t, "other CA")}
}

func randomUUID(t *testing.T) sc.DeviceUUID {
	t.Helper()
	var u sc.DeviceUUID
	if _, err := rand.Read(u[:]); err != nil {
		t.Fatal(err)
	}
	u[6] = u[6]&0x0F | 0x40 // RFC 4122 version 4
	u[8] = u[8]&0x3F | 0x80
	return u
}

// --- the wire --------------------------------------------------------------

// wireMsg is one BVLC-SC message go-bacnet sent or received.
type wireMsg struct {
	conn int
	out  bool // sent by go-bacnet
	at   time.Time
	m    bvlcsc.Message
	err  error // the decoding error, when the message did not decode
}

// wire records the BVLC-SC messages of every connection of one node or
// hub, decoded by the core module's codec, as BACnet/SC exchange evidence.
type wire struct {
	mu    sync.Mutex
	conns int
	msgs  []wireMsg
}

func (w *wire) wrap(c sc.Conn) sc.Conn {
	w.mu.Lock()
	w.conns++
	id := w.conns
	w.mu.Unlock()
	return &recConn{Conn: c, w: w, id: id}
}

func (w *wire) add(id int, out bool, b []byte) {
	cp := append([]byte(nil), b...)
	m, err := bvlcsc.Parse(cp, bacnet.DecodeLimits{})
	w.mu.Lock()
	w.msgs = append(w.msgs, wireMsg{conn: id, out: out, at: time.Now(), m: m, err: err})
	w.mu.Unlock()
}

func (w *wire) snapshot() []wireMsg {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]wireMsg(nil), w.msgs...)
}

// count returns the messages of function f in direction out.
func (w *wire) count(out bool, f bvlcsc.Function) int {
	n := 0
	for _, m := range w.snapshot() {
		if m.out == out && m.err == nil && m.m.Function == f {
			n++
		}
	}
	return n
}

// waitFor waits until pred holds for a recorded message.
func (w *wire) waitFor(d time.Duration, pred func(wireMsg) bool) (wireMsg, bool) {
	deadline := time.Now().Add(d)
	for {
		for _, m := range w.snapshot() {
			if pred(m) {
				return m, true
			}
		}
		if time.Now().After(deadline) {
			return wireMsg{}, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// summary lists the functions exchanged, for the test log.
func (w *wire) summary() string {
	var b strings.Builder
	for _, m := range w.snapshot() {
		dir := "<-"
		if m.out {
			dir = "->"
		}
		if m.err != nil {
			fmt.Fprintf(&b, "[%d %s undecodable: %v] ", m.conn, dir, m.err)
			continue
		}
		fmt.Fprintf(&b, "[%d %s %v", m.conn, dir, m.m.Function)
		for _, o := range m.m.DestOptions {
			fmt.Fprintf(&b, " dest-opt %d", o.Type)
		}
		for _, o := range m.m.DataOptions {
			fmt.Fprintf(&b, " data-opt %d", o.Type)
		}
		b.WriteString("] ")
	}
	return b.String()
}

type recConn struct {
	sc.Conn
	w  *wire
	id int
}

func (c *recConn) ReadMessage(ctx context.Context) ([]byte, error) {
	b, err := c.Conn.ReadMessage(ctx)
	if err == nil {
		c.w.add(c.id, false, b)
	}
	return b, err
}

func (c *recConn) WriteMessage(ctx context.Context, p []byte) error {
	err := c.Conn.WriteMessage(ctx, p)
	if err == nil {
		c.w.add(c.id, true, p)
	}
	return err
}

type recDialer struct {
	d sc.Dialer
	w *wire
}

func (d recDialer) Dial(ctx context.Context, r sc.DialRequest) (sc.Conn, error) {
	c, err := d.d.Dial(ctx, r)
	if err != nil {
		return nil, err
	}
	return d.w.wrap(c), nil
}

type recListener struct {
	l sc.Listener
	w *wire
}

func (l recListener) Listen(r sc.ListenRequest) (sc.Acceptor, error) {
	a, err := l.l.Listen(r)
	if err != nil {
		return nil, err
	}
	return recAcceptor{Acceptor: a, w: l.w}, nil
}

type recAcceptor struct {
	sc.Acceptor
	w *wire
}

func (a recAcceptor) Accept(ctx context.Context) (sc.Conn, error) {
	c, err := a.Acceptor.Accept(ctx)
	if err != nil {
		return nil, err
	}
	return a.w.wrap(c), nil
}

// --- facts -----------------------------------------------------------------

// facts records the facts of one node or hub.
type facts struct {
	mu   sync.Mutex
	list []sc.Fact
}

func (f *facts) observe(x sc.Fact) {
	f.mu.Lock()
	f.list = append(f.list, x)
	f.mu.Unlock()
}

func (f *facts) snapshot() []sc.Fact {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sc.Fact(nil), f.list...)
}

func (f *facts) count(k sc.FactKind) int {
	n := 0
	for _, x := range f.snapshot() {
		if x.Kind == k {
			n++
		}
	}
	return n
}

// waitFor waits until a fact satisfies pred.
func (f *facts) waitFor(d time.Duration, pred func(sc.Fact) bool) (sc.Fact, bool) {
	deadline := time.Now().Add(d)
	for {
		for _, x := range f.snapshot() {
			if pred(x) {
				return x, true
			}
		}
		if time.Now().After(deadline) {
			return sc.Fact{}, false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func kind(k sc.FactKind) func(sc.Fact) bool { return func(x sc.Fact) bool { return x.Kind == k } }

func (f *facts) summary() string {
	var b strings.Builder
	for _, x := range f.snapshot() {
		fmt.Fprintf(&b, "[%v conn %d", x.Kind, x.Conn.ID)
		if x.Err != nil {
			fmt.Fprintf(&b, ": %v", x.Err)
		}
		b.WriteString("] ")
	}
	return b.String()
}

// --- go-bacnet nodes, hubs, clients and servers ----------------------------

type goNode struct {
	*sc.Node
	wire  *wire
	facts *facts
}

// legacyHello is the legacy compatibility mode of go-bacnet's peers
// towards bacnet-stack 1.7.0, which predates the Hello header option
// (protocol revision 29): no Hello option in a Connect-Request or
// Connect-Accept (sc.NodeConfig.LegacyHello, sc.HubConfig.LegacyHello).
// Only the regression scenario between go-bacnet's own peers uses the
// default (defaultHello).
const legacyHello = true

// defaultHello selects go-bacnet's default for a node: the Hello option
// in every Connect-Request (AB.2.3.1.2).
func defaultHello(c *sc.NodeConfig) { c.LegacyHello = false }

// newGoNode starts a node towards primary and failover, in the legacy
// compatibility mode unless mod changes it.
func newGoNode(t *testing.T, id identity, primary, failover string, mod func(*sc.NodeConfig)) *goNode {
	t.Helper()
	g := &goNode{wire: &wire{}, facts: &facts{}}
	cfg := sc.NodeConfig{
		DeviceUUID:     randomUUID(t),
		PrimaryHubURI:  primary,
		FailoverHubURI: failover,
		TLS:            id.tls,
		Dialer:         recDialer{d: scws.Dialer{}, w: g.wire},
		Reconnect:      time.Second,
		ConnectWait:    5 * time.Second,
		Observer:       g.facts.observe,
		Verify:         sc.VerifyOptions{Issuers: []*x509.Certificate{id.trust}},
		LegacyHello:    legacyHello,
	}
	if mod != nil {
		mod(&cfg)
	}
	n, err := sc.NewNode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.Node = n
	t.Cleanup(func() {
		_ = n.Close()
		if t.Failed() {
			t.Logf("node facts: %s", g.facts.summary())
			t.Logf("node wire: %s", g.wire.summary())
		}
	})
	return g
}

func (g *goNode) waitConnected(t *testing.T, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	if err := g.WaitConnected(ctx); err != nil {
		t.Fatalf("node not connected: %v; facts: %s", err, g.facts.summary())
	}
}

type goHub struct {
	*sc.Hub
	port  int
	wire  *wire
	facts *facts
	once  sync.Once
	err   error
}

// close closes the hub function once.
func (g *goHub) close() error {
	g.once.Do(func() { g.err = g.Close() })
	return g.err
}

// newGoHub starts a hub function on all addresses of port (0: a free
// port), in the legacy compatibility mode unless mod changes it.
func newGoHub(t *testing.T, id identity, port int, mod ...func(*sc.HubConfig)) *goHub {
	t.Helper()
	if port == 0 {
		port = freePort(t)
	}
	g := &goHub{port: port, wire: &wire{}, facts: &facts{}}
	cfg := sc.HubConfig{
		DeviceUUID:  randomUUID(t),
		TLS:         id.tls,
		Listener:    recListener{l: scws.Listener{Address: fmt.Sprintf(":%d", port)}, w: g.wire},
		Observer:    g.facts.observe,
		Verify:      sc.VerifyOptions{Issuers: []*x509.Certificate{id.trust}},
		LegacyHello: legacyHello,
	}
	for _, m := range mod {
		m(&cfg)
	}
	h, err := sc.NewHub(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.Hub = h
	t.Cleanup(func() {
		_ = g.close()
		if t.Failed() {
			t.Logf("hub facts: %s", g.facts.summary())
			t.Logf("hub wire: %s", g.wire.summary())
		}
	})
	return g
}

// uriForContainer is the URI of the hub as a container reaches it.
func (g *goHub) uriForContainer() string {
	return fmt.Sprintf("wss://%s:%d/", hostAlias, g.port)
}

// uriForHost is the URI of the hub as this process reaches it.
func (g *goHub) uriForHost() string { return fmt.Sprintf("wss://127.0.0.1:%d/", g.port) }

func newClient(t *testing.T, n *sc.Node) *client.Client {
	t.Helper()
	c, err := client.New(client.WithTransport(n), client.WithTransactionOptions(3*time.Second, 2, 3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func serveDevice(t *testing.T, n *sc.Node, inst uint32) {
	t.Helper()
	dev, err := object.NewDevice(object.DeviceConfig{Instance: inst, Name: fmt.Sprintf("go-bacnet-%d", inst),
		VendorID: 999, VendorName: "otfabric", ModelName: "go-bacnet", FirmwareRevision: "interop",
		ApplicationSoftwareVersion: "interop"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := bacserver.New(dev, bacserver.WithTransport(n))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
}

// readDeviceName discovers device inst (Who-Is broadcast on the SC
// network, I-Am) and reads its Object_Name.
func readDeviceName(ctx context.Context, c *client.Client, inst uint32) (string, error) {
	lo, hi := inst, inst
	var target client.Target
	for found := false; !found; {
		if err := c.SendWhoIs(ctx, sc.BroadcastVMAC.Endpoint(), true, client.DiscoveryOptions{LowLimit: &lo, HighLimit: &hi}); err != nil {
			return "", err
		}
		deadline := time.After(2 * time.Second)
	wait:
		for {
			for _, o := range c.Devices() {
				if o.Instance == inst {
					found, target = true, o.Target()
					break wait
				}
			}
			select {
			case <-ctx.Done():
				return "", fmt.Errorf("no I-Am from %d: %w", inst, ctx.Err())
			case <-deadline:
				break wait
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	v, err := c.ReadProperty(ctx, target, bacnet.ObjectIdentifier{Type: bacnet.ObjectTypeDevice, Instance: inst},
		bacnet.PropertyReference{Identifier: bacnet.PropertyObjectName})
	if err != nil {
		return "", err
	}
	if v.Kind != bacnet.ValueCharacterString {
		return "", fmt.Errorf("Object_Name of kind %v", v.Kind)
	}
	return v.Character.Value, nil
}

func mustReadName(t *testing.T, c *client.Client, inst uint32, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	got, err := readDeviceName(ctx, c, inst)
	if err != nil {
		t.Fatalf("read Object_Name of %d: %v", inst, err)
	}
	if want != "" && got != want {
		t.Fatalf("Object_Name of %d: %q, want %q", inst, got, want)
	}
	t.Logf("Object_Name of %d: %q", inst, got)
}

// rawDial opens a WebSocket connection to a hub with cfg as it is (no
// sc.TLSConfigWith), for the TLS scenarios that go-bacnet's own configuration
// refuses to produce.
func rawDial(ctx context.Context, uri string, cfg *tls.Config) (sc.Conn, error) {
	cfg = cfg.Clone()
	cfg.NextProtos = []string{"http/1.1"}
	return scws.Dialer{}.Dial(ctx, sc.DialRequest{URI: uri, Subprotocol: sc.SubprotocolHub, TLS: cfg, MaxMessage: 0x10000})
}

// connectRaw sends a Connect-Request on c and returns the function of the
// answer.
func connectRaw(ctx context.Context, c sc.Conn, t *testing.T) (bvlcsc.Function, error) {
	vmac, err := sc.RandomVMAC(nil)
	if err != nil {
		return 0, err
	}
	req, err := bvlcsc.Append(nil, bvlcsc.Message{Function: bvlcsc.FunctionConnectRequest, MessageID: 1,
		Payload: bvlcsc.Connect{VMAC: bvlcsc.VMAC(vmac), DeviceUUID: randomUUID(t), MaxBVLCLength: 1600, MaxNPDULength: 1497}.Append(nil)})
	if err != nil {
		return 0, err
	}
	if err := c.WriteMessage(ctx, req); err != nil {
		return 0, err
	}
	b, err := c.ReadMessage(ctx)
	if err != nil {
		return 0, err
	}
	m, err := bvlcsc.Parse(b, bacnet.DecodeLimits{})
	if err != nil {
		return 0, err
	}
	return m.Function, nil
}

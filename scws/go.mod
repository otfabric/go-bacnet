module github.com/otfabric/go-bacnet/scws

go 1.26

require (
	github.com/coder/websocket v1.8.15
	github.com/otfabric/go-bacnet v0.16.0
)

// The library of this repository, as it is here.
replace github.com/otfabric/go-bacnet => ../

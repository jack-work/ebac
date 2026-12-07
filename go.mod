module github.com/jack-work/ebac

go 1.25.8

require (
	github.com/jack-work/ebac/sdk v0.0.0
	github.com/jack-work/figaro v0.76.1
	github.com/jack-work/jkrpc v0.1.0
)

replace github.com/jack-work/ebac/sdk => ./sdk

require github.com/coder/websocket v1.8.14 // indirect

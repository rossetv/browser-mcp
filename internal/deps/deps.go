//go:build deps

// Package deps holds the modules in go.mod before the packages that use them exist.
package deps

import (
	_ "github.com/coder/websocket"
	_ "github.com/golang-jwt/jwt/v5"
	_ "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "golang.org/x/net/publicsuffix"
)

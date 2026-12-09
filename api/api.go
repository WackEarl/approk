// Package api holds the OpenAPI description of the HTTP API of approk. The
// server serves it at GET /api/v1/openapi.yaml, and a test keeps it in step
// with the routes of the server.
package api

import _ "embed"

// Spec is the OpenAPI 3.1 document, as YAML.
//
//go:embed openapi.yaml
var Spec []byte

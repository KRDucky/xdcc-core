// SPDX-License-Identifier: GPL-3.0-or-later

// Package api holds the OpenAPI description of the app's HTTP API, which the
// app serves at /api/v1/openapi.yaml.
package api

import _ "embed" // for the description

// OpenAPI is openapi.yaml.
//
//go:embed openapi.yaml
var OpenAPI []byte

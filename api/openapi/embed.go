// Package openapi holds the copies of the files of constellation-contracts
// that the service reads at run time: the OpenAPI file, for the
// x-required-scopes values of the operations, the permission manifest of the
// pager service, and the event type registration of the pager service.
package openapi

import "embed"

// Spec is the OpenAPI file of constellation-contracts.
//
//go:embed Constellation.Pager.openapi.yaml
var Spec []byte

// Files holds the permission manifest as pager-manifest.json and the event
// type registration as pager-event-types.json.
//
//go:embed pager-manifest.json pager-event-types.json
var Files embed.FS

// Paths of the files in Files.
const (
	// PagerManifestPath is the path of the permission manifest.
	PagerManifestPath = "pager-manifest.json"
	// PagerEventTypesPath is the path of the event type registration.
	PagerEventTypesPath = "pager-event-types.json"
)

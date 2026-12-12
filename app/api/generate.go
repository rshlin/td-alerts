// Package api is the web layer generated from api/openapi.yaml: models, gin routes, the strict
// server interface and the embedded spec. Do not edit types.gen.go or server.gen.go; change the spec and run
// `go generate ./...`.
package api

//go:generate go tool oapi-codegen -config types.config.yaml ../../api/openapi.yaml
//go:generate go tool oapi-codegen -config server.config.yaml ../../api/openapi.yaml

// Package ipc содержит публичный контракт локального API v1.
package ipc

import _ "embed"

// Registry — единственный источник схем для сервера и тестов.
//
//go:embed registry.json
var Registry string

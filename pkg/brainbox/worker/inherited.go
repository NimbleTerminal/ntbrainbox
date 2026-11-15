// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package worker

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"time"
)

// HostFD is the file descriptor a confined worker inherits for its frame
// stream to the host. Standard input, output and error stay free for the
// harness's own output.
const HostFD = 3

// ServeInherited runs d against the frame stream on [HostFD]. It is the
// whole main function of a worker binary: build a driver, call this, exit.
func ServeInherited(ctx context.Context, d Driver) error {
	f := os.NewFile(HostFD, "host")
	if f == nil {
		return errors.New("worker: no host connection on fd 3")
	}
	defer f.Close()
	return Serve(ctx, f, d)
}

// ProxyClient returns an HTTP client whose every connection goes to the Unix
// socket at socketPath, whatever host a request names. A confined worker
// whose only way out is a host-owned proxy socket uses it for all its HTTP:
// the host named in a URL then selects one of the proxy's upstreams, and
// nothing is resolved or dialled by name inside the sandbox.
func ProxyClient(socketPath string) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		// The proxy is on the same machine; nothing here needs a proxy of
		// its own or an environment to configure one.
		Proxy:               nil,
		MaxIdleConns:        8,
		IdleConnTimeout:     30 * time.Second,
		ForceAttemptHTTP2:   false,
		DisableCompression:  true,
		TLSHandshakeTimeout: 10 * time.Second,
	}}
}

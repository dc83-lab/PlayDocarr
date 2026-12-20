package server

import (
	"io"
	"net/http"
	"net/http/httptest"
)

// localRequest is httptest.NewRequest addressed to this machine by a
// loopback name, as a browser on the server itself sends it: the tokenless
// owner rule holds only for such a Host.
func localRequest(method, target string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, target, body)
	r.Host = "127.0.0.1:8787"
	return r
}

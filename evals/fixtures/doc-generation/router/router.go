// Package router dispatches HTTP requests by method and path.
package router

import "net/http"

// Handler is a standard HTTP handler.
type Handler = http.HandlerFunc

// Router maps exact method/path pairs to handlers.
type Router struct{ routes map[string]Handler }

// New creates an empty router.
func New() *Router { return &Router{routes: make(map[string]Handler)} }

// Handle registers handler for an exact method and path.
func (r *Router) Handle(method, path string, handler Handler) {
	r.routes[method+" "+path] = handler
}

// ServeHTTP dispatches a request or returns 404.
func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if handler, ok := r.routes[req.Method+" "+req.URL.Path]; ok {
		handler(w, req)
		return
	}
	http.NotFound(w, req)
}

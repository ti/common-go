package http

import (
	"net/http"
)

type options struct {
	client      *http.Client
	maxResponse int64
}

// Option the Option of http
type Option func(*options)

func evaluateOptions(opts []Option) *options {
	opt := &options{}
	for _, o := range opts {
		o(opt)
	}
	return opt
}

// WithHTTPClient with custom httpclient
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) {
		o.client = client
	}
}

// WithMaxResponse is maxResponse=N of the URI, which comes before it: the most
// bytes that Request reads of an answer. 0 is no limit.
func WithMaxResponse(bytes int64) Option {
	return func(o *options) {
		o.maxResponse = bytes
	}
}

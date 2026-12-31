package http

import (
	"strings"
	"sync"

	prom "github.com/prometheus/client_golang/prometheus"
)

var defaultClientMetrics *clientMetrics

func init() {
	defaultClientMetrics = newClientMetrics()
	prom.MustRegister(defaultClientMetrics.clientHandledCounter)
	prom.MustRegister(defaultClientMetrics.clientHandledHistogram)
}

// clientMetrics represents a collection of metrics to be registered on a
// Prometheus metrics registry for a http client.
type clientMetrics struct {
	clientHandledCounter       *prom.CounterVec
	clientHandledHistogram     *prom.HistogramVec
	clientHandledHistogramOpts prom.HistogramOpts
}

// newClientMetrics returns a ClientMetrics object. Use a new instance of
// ClientMetrics when not using the default Prometheus metrics registry, for
// example when wanting to control, which metrics are added to a registry as
// opposed to automatically adding metrics via init functions.
func newClientMetrics() *clientMetrics {
	opts := prom.HistogramOpts{
		Name:    "http_client_handling_seconds",
		Help:    "Histogram of response latency (seconds) of the http until it is finished by the application.",
		Buckets: prom.DefBuckets,
	}
	return &clientMetrics{
		clientHandledCounter: prom.NewCounterVec(
			prom.CounterOpts{
				Name: "http_client_handled_total",
				Help: "Total number of RPCs completed by the client, regardless of success or failure.",
			}, []string{"http_scheme", "http_service", "http_path", "http_status"}),
		clientHandledHistogramOpts: opts,
		clientHandledHistogram: prom.NewHistogramVec(
			opts,
			[]string{"http_scheme", "http_service", "http_path"},
		),
	}
}

const (
	// maxMetricPaths is the most values the http_path label has per client. A
	// client of an API has some dozens of paths; more means that they hold ids.
	maxMetricPaths = 200
	// otherPaths is the label of every path beyond that.
	otherPaths = "other"
)

// pathLabels gives the http_path label of the requests of one client. An id in a
// path makes a series of its own of every id, a counter and the buckets of a
// histogram, which stay in the memory of the process and of Prometheus until the
// process ends.
type pathLabels struct {
	mu   sync.RWMutex
	seen map[string]struct{}
}

// label returns path without its query, or otherPaths when the client has used
// maxMetricPaths other paths already. A path that has a label keeps it.
func (p *pathLabels) label(path string) string {
	path, _, _ = strings.Cut(path, "?")
	p.mu.RLock()
	_, ok := p.seen[path]
	full := len(p.seen) >= maxMetricPaths
	p.mu.RUnlock()
	if ok {
		return path
	}
	if full {
		return otherPaths
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.seen[path]; ok {
		return path
	}
	if len(p.seen) >= maxMetricPaths {
		return otherPaths
	}
	if p.seen == nil {
		p.seen = map[string]struct{}{}
	}
	path = strings.Clone(path) // not the query it was cut from
	p.seen[path] = struct{}{}
	return path
}

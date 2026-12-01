// Package server exposes the provider over the external-dns webhook protocol
// and serves health and metrics endpoints on a second listener.
package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	log "github.com/sirupsen/logrus"
	extprovider "sigs.k8s.io/external-dns/provider"
	"sigs.k8s.io/external-dns/provider/webhook/api"
)

// maxBodySize matches the default limit of external-dns for webhook payloads.
const maxBodySize = 32 << 20

// Metrics counts the requests sent to the RcodeZero API.
type Metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// NewMetrics registers the metrics with reg.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "rcodezero_api_requests_total",
			Help: "Requests sent to the RcodeZero API by method and HTTP status code (0: no response).",
		}, []string{"method", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "rcodezero_api_request_duration_seconds",
			Help:    "Duration of requests to the RcodeZero API.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method"}),
	}
	reg.MustRegister(m.requests, m.duration)
	return m
}

// Observe records one API request.
func (m *Metrics) Observe(method string, statusCode int, d time.Duration) {
	m.requests.WithLabelValues(method, strconv.Itoa(statusCode)).Inc()
	m.duration.WithLabelValues(method).Observe(d.Seconds())
}

// WebhookHandler returns the handler implementing the webhook protocol.
func WebhookHandler(p extprovider.Provider) http.Handler {
	s := api.WebhookServer{Provider: p, MaxBodySize: maxBodySize}
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", s.NegotiateHandler)
	mux.HandleFunc(api.UrlRecords, s.RecordsHandler)
	mux.HandleFunc(api.UrlAdjustEndpoints, s.AdjustEndpointsHandler)
	return mux
}

// HealthHandler returns the handler for probes and metrics.
func HealthHandler(gatherer prometheus.Gatherer) http.Handler {
	ok := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", ok)
	mux.HandleFunc("/readyz", ok)
	mux.Handle("/metrics", promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{}))
	return mux
}

// Run serves both listeners until ctx is cancelled or one of them fails.
func Run(ctx context.Context, webhookAddr string, webhook http.Handler, healthAddr string, health http.Handler) error {
	servers := []*http.Server{
		// Reading and writing zones with thousands of records takes a while.
		{Addr: webhookAddr, Handler: webhook, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: time.Minute, WriteTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute},
		{Addr: healthAddr, Handler: health, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: time.Minute},
	}
	errc := make(chan error, len(servers))
	for _, s := range servers {
		l, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return err
		}
		log.Infof("listening on %s", l.Addr())
		go func() { errc <- s.Serve(l) }()
	}

	var err error
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, s := range servers {
		_ = s.Shutdown(shutdownCtx)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

package ai

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// WithMeasurementPurpose labels measurements on an already resolved client.
func (c *Client) WithMeasurementPurpose(purpose string) *Client {
	copied := *c
	copied.measurementPurpose = purpose
	return &copied
}

type jsonMeasurementKey struct{}

type jsonMeasurement struct {
	client      *Client
	attempts    int
	escapeRetry bool
}

func (c *Client) doMeasured(hc *http.Client, req *http.Request, body map[string]any, streaming bool) (*http.Response, error) {
	if c.measurementPurpose == "" {
		return hc.Do(req)
	}
	start := time.Now()
	resp, err := hc.Do(req)
	status := 0
	if resp != nil {
		status = resp.StatusCode
	}
	effort, _ := body["reasoning_effort"].(string)
	for _, key := range []string{"reasoning", "output_config"} {
		if config, ok := body[key].(map[string]any); ok {
			effort, _ = config["effort"].(string)
		}
	}
	thinking, _ := body["thinking"].(map[string]any)
	logf("model_http_measure purpose=%q model=%q api=%q via_node=%t status=%d response_wait_ms=%d response_wait_timeout=%t client_timeout_ms=%d effort=%q thinking=%q",
		c.measurementPurpose, c.cfg.Model, c.cfg.API, c.cfg.ViaMachine != "", status, time.Since(start).Milliseconds(),
		measurementTimeout(err), hc.Timeout.Milliseconds(), measurementEffort(effort), thinking["type"])
	if err == nil {
		resp.Body = &measuredBody{ReadCloser: resp.Body, client: c, streaming: streaming && resp.StatusCode == http.StatusOK}
	}
	return resp, err
}

type measuredBody struct {
	io.ReadCloser
	client    *Client
	streaming bool
	reported  bool
}

func (b *measuredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if !b.reported && measurementTimeout(err) {
		b.reported = true
		logf("model_http_body_timeout purpose=%q model=%q api=%q streaming=%t client_deadline=%t",
			b.client.measurementPurpose, b.client.cfg.Model, b.client.cfg.API, b.streaming,
			errors.Is(err, context.DeadlineExceeded))
	}
	return n, err
}

func measurementTimeout(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout())
}

func measurementEffort(effort string) string {
	switch effort {
	case "", "none", "off", "disabled", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return effort
	default:
		return "custom"
	}
}

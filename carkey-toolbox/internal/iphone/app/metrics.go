package app

import (
	"time"

	"carkey-toolbox/internal/iphone/domain"
	"carkey-toolbox/internal/iphone/plist"
)

// Metrics is a snapshot of command statistics since the application started.
type Metrics struct {
	Submitted        int                      `json:"submitted"`
	Acknowledged     int                      `json:"acknowledged"`
	Failed           int                      `json:"failed"`
	TimedOut         int                      `json:"timed_out"`
	SuccessRate      float64                  `json:"success_rate"` // acknowledged / finished
	TimeoutRate      float64                  `json:"timeout_rate"`
	SubmitAvgMS      float64                  `json:"submit_avg_ms"`
	SubmitMaxMS      int64                    `json:"submit_max_ms"`
	CompletionAvgMS  float64                  `json:"completion_avg_ms"` // created -> acknowledged
	CompletionMaxMS  int64                    `json:"completion_max_ms"`
	FailuresByKind   map[domain.Kind]int      `json:"failures_by_kind"`
	PerDevice        map[string]DeviceMetrics `json:"per_device"`
	SinceApplication time.Time                `json:"since"`
}

// DeviceMetrics are per-device counters.
type DeviceMetrics struct {
	Name         string `json:"name"`
	Acknowledged int    `json:"acknowledged"`
	Failed       int    `json:"failed"`
	TimedOut     int    `json:"timed_out"`
}

type metrics struct {
	m                     Metrics
	submitSum, complSum   time.Duration
	submitCnt, complCount int
}

func newMetrics() metrics {
	return metrics{m: Metrics{FailuresByKind: map[domain.Kind]int{}, PerDevice: map[string]DeviceMetrics{}, SinceApplication: time.Now()}}
}

func (m *metrics) submitted(d time.Duration) {
	m.m.Submitted++
	m.submitSum += d
	m.submitCnt++
	if ms := d.Milliseconds(); ms > m.m.SubmitMaxMS {
		m.m.SubmitMaxMS = ms
	}
}

func (m *metrics) finished(c *domain.Command) {
	pd := m.m.PerDevice[c.DeviceID]
	pd.Name = c.DeviceName
	switch c.State {
	case domain.StateAcknowledged:
		m.m.Acknowledged++
		pd.Acknowledged++
		if c.CompletedAt != nil {
			d := c.CompletedAt.Sub(c.CreatedAt)
			m.complSum += d
			m.complCount++
			if ms := d.Milliseconds(); ms > m.m.CompletionMaxMS {
				m.m.CompletionMaxMS = ms
			}
		}
	case domain.StateTimedOut:
		m.m.TimedOut++
		pd.TimedOut++
		m.m.FailuresByKind[c.ErrorKind]++
	case domain.StateFailed:
		m.m.Failed++
		pd.Failed++
		m.m.FailuresByKind[c.ErrorKind]++
	}
	m.m.PerDevice[c.DeviceID] = pd
}

// Metrics returns a snapshot.
func (s *Service) Metrics() Metrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.metrics.m
	out.FailuresByKind = map[domain.Kind]int{}
	for k, v := range s.metrics.m.FailuresByKind {
		out.FailuresByKind[k] = v
	}
	out.PerDevice = map[string]DeviceMetrics{}
	for k, v := range s.metrics.m.PerDevice {
		out.PerDevice[k] = v
	}
	if s.metrics.submitCnt > 0 {
		out.SubmitAvgMS = float64(s.metrics.submitSum.Milliseconds()) / float64(s.metrics.submitCnt)
	}
	if s.metrics.complCount > 0 {
		out.CompletionAvgMS = float64(s.metrics.complSum.Milliseconds()) / float64(s.metrics.complCount)
	}
	if done := out.Acknowledged + out.Failed + out.TimedOut; done > 0 {
		out.SuccessRate = float64(out.Acknowledged) / float64(done)
		out.TimeoutRate = float64(out.TimedOut) / float64(done)
	}
	return out
}

func parseDict(raw []byte) (map[string]any, error) {
	v, err := plist.Unmarshal(raw)
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	return m, nil
}

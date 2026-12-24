// Package nudge logs observations for tuning automation.
package nudge

import (
	"time"

	"go.uber.org/zap"
)

// Event is one reserved observation in a nudge's sequence.
type Event struct {
	Phase             string
	ID                string
	Seq               int
	Domain            string
	Subject           string
	MeasurementEntity string
	StartedAt         time.Time
	Fields            []zap.Field
}

// Log writes an INFO event using the application's encoder.
func (e Event) Log(logger *zap.Logger) {
	fields := []zap.Field{
		zap.Int("nudge_schema", 1), zap.String("nudge_phase", e.Phase),
		zap.String("nudge_id", e.ID), zap.Int("seq", e.Seq),
		zap.String("domain", e.Domain), zap.String("subject", e.Subject),
		zap.String("measurement_entity", e.MeasurementEntity),
		zap.Time("started_at", e.StartedAt),
	}
	logger.Info("nudge", append(fields, e.Fields...)...)
}

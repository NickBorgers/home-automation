package vacuum

import (
	"fmt"
	"os"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
)

// Config models the vacuum plugin's YAML configuration.
//
// The announcement subtrees drive the error announcer. The scheduler subtree
// drives the dirty-room scheduler (see scheduler_config.go). entity_id is
// still reserved.
type Config struct {
	Vacuum struct {
		// EntityID is reserved for future use (start/pause/stop service calls).
		EntityID      string `yaml:"entity_id"`
		ErrorSensorID string `yaml:"error_sensor_id"`
		NoErrorValue  string `yaml:"no_error_value"`

		Announcement      AnnouncementConfig      `yaml:"announcement"`
		ClearAnnouncement ClearAnnouncementConfig `yaml:"clear_announcement"`

		// Scheduler is the dirty-room scheduler. Problems in it are kept in
		// Scheduler.Err and do not fail LoadConfig.
		Scheduler SchedulerConfig `yaml:"scheduler"`
	} `yaml:"vacuum"`
}

// AnnouncementConfig governs error TTS behavior.
type AnnouncementConfig struct {
	// RepeatInterval is parsed from a Go duration string (e.g. "2h").
	RepeatIntervalRaw string `yaml:"repeat_interval"`

	MessagePrefix string `yaml:"message_prefix"`

	// Speakers overrides the notifier's default_speakers. Leave it empty so
	// errors play on the shared announcement list.
	Speakers []string `yaml:"speakers"`

	// RepeatInterval holds the parsed duration. Populated by LoadConfig.
	RepeatInterval time.Duration `yaml:"-"`
}

// ClearAnnouncementConfig governs the TTS confirmation sent when an error clears.
// It plays on the notifier's default_speakers, like every other announcement.
type ClearAnnouncementConfig struct {
	Message              string                `yaml:"message"`
	ConfirmationDelayRaw string                `yaml:"confirmation_delay"`
	ResolutionConditions []ResolutionCondition `yaml:"resolution_conditions"`
	// SelfClearingErrors lists the error texts that the robot drops by itself, for example when it gives up and
	// drives home. They clear without a confirmation. An absent key means defaultSelfClearingErrors; an empty
	// list means none.
	SelfClearingErrors []string      `yaml:"self_clearing_errors"`
	ConfirmationDelay  time.Duration `yaml:"-"`
}

// ResolutionCondition is an HA entity whose state must match ResolvedValue
// before an error-sensor clear can be announced as a recovery.
type ResolutionCondition struct {
	EntityID      string `yaml:"entity_id"`
	ResolvedValue string `yaml:"resolved_value"`
}

// Default values applied when fields are missing from the YAML file.
const (
	defaultErrorSensorID  = "sensor.valetudo_mellowslimyloris_error"
	defaultNoErrorValue   = "No error"
	defaultRepeatInterval = 2 * time.Hour
	defaultMessagePrefix  = "Casper needs attention"
	defaultClearMessage   = "You have satisfied Casper"
	defaultClearDelay     = 30 * time.Second
)

// defaultSelfClearingErrors applies when self_clearing_errors is absent.
var defaultSelfClearingErrors = []string{"Cannot reach target"}

// LoadConfig reads the vacuum plugin config from a YAML file. Missing fields
// fall back to conservative defaults so a partially-specified config still works.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read vacuum config: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse vacuum config: %w", err)
	}

	if err := cfg.applyDefaultsAndValidate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaultsAndValidate() error {
	if c.Vacuum.ErrorSensorID == "" {
		c.Vacuum.ErrorSensorID = defaultErrorSensorID
	}
	if c.Vacuum.NoErrorValue == "" {
		c.Vacuum.NoErrorValue = defaultNoErrorValue
	}
	if c.Vacuum.Announcement.MessagePrefix == "" {
		c.Vacuum.Announcement.MessagePrefix = defaultMessagePrefix
	}
	if c.Vacuum.ClearAnnouncement.Message == "" {
		c.Vacuum.ClearAnnouncement.Message = defaultClearMessage
	}
	if c.Vacuum.ClearAnnouncement.ConfirmationDelayRaw == "" {
		c.Vacuum.ClearAnnouncement.ConfirmationDelay = defaultClearDelay
	} else {
		d, err := time.ParseDuration(c.Vacuum.ClearAnnouncement.ConfirmationDelayRaw)
		if err != nil || d <= 0 {
			return fmt.Errorf("vacuum.clear_announcement.confirmation_delay must be a positive duration: %q",
				c.Vacuum.ClearAnnouncement.ConfirmationDelayRaw)
		}
		c.Vacuum.ClearAnnouncement.ConfirmationDelay = d
	}
	if c.Vacuum.ClearAnnouncement.SelfClearingErrors == nil {
		c.Vacuum.ClearAnnouncement.SelfClearingErrors = slices.Clone(defaultSelfClearingErrors)
	}
	for _, condition := range c.Vacuum.ClearAnnouncement.ResolutionConditions {
		if condition.EntityID == "" || condition.ResolvedValue == "" {
			return fmt.Errorf("vacuum.clear_announcement resolution conditions require entity_id and resolved_value")
		}
	}

	if c.Vacuum.Announcement.RepeatIntervalRaw == "" {
		c.Vacuum.Announcement.RepeatInterval = defaultRepeatInterval
	} else {
		d, err := time.ParseDuration(c.Vacuum.Announcement.RepeatIntervalRaw)
		if err != nil {
			return fmt.Errorf("parse vacuum.announcement.repeat_interval %q: %w",
				c.Vacuum.Announcement.RepeatIntervalRaw, err)
		}
		if d <= 0 {
			return fmt.Errorf("vacuum.announcement.repeat_interval must be positive, got %s", d)
		}
		c.Vacuum.Announcement.RepeatInterval = d
	}
	c.Vacuum.Scheduler.errorSensorID = c.Vacuum.ErrorSensorID
	c.Vacuum.Scheduler.applyDefaultsAndValidate()
	return nil
}

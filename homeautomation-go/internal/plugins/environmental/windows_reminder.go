package environmental

import (
	"context"
	"errors"
	"fmt"
	"time"

	"homeautomation/internal/alert"
	"homeautomation/internal/ha"
	"homeautomation/internal/notify"

	"go.uber.org/zap"
)

const (
	// WindowsOpenEntityID is the Home Assistant toggle for windows-open mode, in which heating and cooling pause.
	WindowsOpenEntityID = "input_boolean.hvac_windows_open"

	// WindowsOpenReminderInterval is how long the toggle stays on between one reminder and the next.
	WindowsOpenReminderInterval = 4 * time.Hour

	// windowsOpenCheckInterval is how often the toggle is read. Reading it on a timer, and not only on its
	// events, also covers a change that happened while the Home Assistant connection was down.
	windowsOpenCheckInterval = time.Minute
)

// startWindowsOpenReminder watches the windows-open toggle and starts the periodic check.
func (m *Manager) startWindowsOpenReminder() {
	if err := m.subHelper.SubscribeToEntity(WindowsOpenEntityID, func(string, *ha.State, *ha.State) {
		m.checkWindowsOpen()
	}); err != nil {
		m.logger.Warn("Failed to subscribe to the windows-open toggle", zap.Error(err))
	}
	m.checkWindowsOpen()
	m.armWindowsOpenCheck()
}

// armWindowsOpenCheck schedules the next periodic check of the toggle.
func (m *Manager) armWindowsOpenCheck() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.alertRepeatStopped {
		return
	}
	m.windowsOpenTimer = m.clock.AfterFunc(windowsOpenCheckInterval, func() {
		m.checkWindowsOpen()
		m.armWindowsOpenCheck()
	})
}

// checkWindowsOpen sends a reminder when the toggle has been on for another WindowsOpenReminderInterval.
// The count comes from the toggle's last_changed, so nothing is stored. The first sight of an "on" toggle,
// for example after a restart, takes the intervals already past as done: it sends nothing for them.
func (m *Manager) checkWindowsOpen() {
	toggle, err := m.haClient.GetState(WindowsOpenEntityID)
	if err != nil || toggle == nil || toggle.State != "on" {
		if err != nil {
			m.logger.Debug("Cannot read the windows-open toggle", zap.Error(err))
		}
		return
	}

	m.mu.Lock()
	intervals := int(m.clock.Since(toggle.LastChanged) / WindowsOpenReminderInterval)
	firstSight := !toggle.LastChanged.Equal(m.windowsOpenSince)
	due := !firstSight && intervals > m.windowsOpenIntervals
	if m.alertRepeatStopped {
		m.mu.Unlock()
		return
	}
	if firstSight || due {
		m.windowsOpenSince = toggle.LastChanged
		m.windowsOpenIntervals = intervals
	}
	m.mu.Unlock()

	if due {
		m.sendWindowsOpenReminder(intervals * int(WindowsOpenReminderInterval/time.Hour))
	}
}

// sendWindowsOpenReminder reminds the household that windows-open mode is still on. It is deferable: the push
// notification always goes out, but nothing is spoken while someone sleeps.
func (m *Manager) sendWindowsOpenReminder(hours int) {
	body := fmt.Sprintf("Windows Open has been on for %d hours. Heating and cooling are paused. "+
		"Turn off Windows Open once the windows are closed.", hours)

	m.logger.Info("Windows-open mode reminder due", zap.Int("hours_on", hours))
	m.shadowTracker.RecordWindowsOpenReminder(body)

	if m.readOnly {
		m.logger.Info("Skipping windows-open reminder send in read-only mode", zap.String("message", body))
		return
	}
	if m.alerter == nil {
		m.logger.Warn("alerter not configured, cannot send windows-open reminder")
		return
	}
	err := m.alerter.Send(context.Background(), alert.Alert{
		Title:   "Windows Open is still on",
		Body:    body,
		Urgency: notify.UrgencyDeferable,
		Tags:    []string{"window"},
	})
	if err != nil && !errors.Is(err, notify.ErrSuppressedAsleep) {
		m.logger.Error("Failed to send windows-open reminder", zap.Error(err))
	}
}

package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"mentorix-backend/internal/apns"
	"mentorix-backend/internal/db/pgconv"
	"mentorix-backend/internal/db/sqlc"
)

const (
	channelPush = "push"

	// activeDeviceWindow is how recently a device must have registered to take the
	// notifications instead of Telegram.
	activeDeviceWindow = 30 * 24 * time.Hour
	// apnsServerErrorDelay is Apple's advice after a 500 or 503.
	apnsServerErrorDelay = 15 * time.Minute
	// unreachablePause is how long a channel that did not answer is left alone, so its
	// timeouts do not keep the one worker from the other channel.
	unreachablePause = backoffBase

	// maxNameRunes keeps the payload far below Apple's 4096 bytes.
	maxNameRunes = 100

	reasonDeadToken = "apns dead token"
)

// pushMessage is the push side of one event. It holds no training result and no trainer
// reply: it is shown on a locked screen.
type pushMessage struct {
	body  func(english bool) string
	route string
	ids   map[string]string
}

func (m pushMessage) payload(eventType, locale string) ([]byte, error) {
	data := map[string]any{
		"aps": map[string]any{
			"alert": map[string]any{"body": m.body(strings.HasPrefix(strings.ToLower(locale), "en"))},
			"sound": "default",
		},
		"type":  eventType,
		"route": m.route,
	}
	for key, id := range m.ids {
		data[key] = id
	}
	return json.Marshal(data)
}

// shortName is name for a notification text, or fallback when there is none.
func shortName(name, fallback string) string {
	if name = strings.TrimSpace(name); name == "" {
		return fallback
	}
	if runes := []rune(name); len(runes) > maxNameRunes {
		return string(runes[:maxNameRunes]) + "…"
	}
	return name
}

// verdict is what one device's answer means.
type verdict int

const (
	verdictAccepted      verdict = iota
	verdictDead                  // Apple will never deliver to this token
	verdictRetry                 // refused for now
	verdictServerError           // 500 or 503
	verdictNoAnswer              // it may or may not have been accepted
	verdictMisconfigured         // our key, topic, headers or payload
	verdictPanic
)

type deviceResult struct {
	device  sqlc.ListActivePushDevicesRow
	verdict verdict
	reason  string
}

// classify reads Apple's answer for one device. Only the answers that say the token
// itself is no good remove the device; anything unknown is treated as our fault.
func classify(device sqlc.ListActivePushDevicesRow, res apns.Response) (verdict, string) {
	if res.Status == http.StatusOK {
		return verdictAccepted, ""
	}
	reason := strings.TrimSpace("apns " + strconv.Itoa(res.Status) + " " + res.Reason)
	switch {
	case res.Status == http.StatusGone:
		known := res.Reason == "Unregistered" || res.Reason == "ExpiredToken"
		// A registration after the time Apple gives means the token works again.
		if known && !res.UnregisteredAt.IsZero() && !device.LastSeenAt.After(res.UnregisteredAt) {
			return verdictDead, reason
		}
		return verdictRetry, reason
	// DeviceTokenNotForTopic is not here: it is as likely a wrong topic of ours, which
	// would remove every registration.
	case res.Status == http.StatusBadRequest && res.Reason == "BadDeviceToken":
		return verdictDead, reason
	case res.Status == http.StatusBadRequest && res.Reason == "IdleTimeout":
		return verdictRetry, reason
	case res.Status == http.StatusTooManyRequests && res.Reason == "TooManyRequests":
		return verdictRetry, reason
	case res.Status >= http.StatusInternalServerError:
		return verdictServerError, reason
	case res.Status >= http.StatusBadRequest:
		return verdictMisconfigured, reason
	default:
		return verdictRetry, reason
	}
}

// pushAll sends the message to the devices at the same time. ctx bounds all of them.
func (w *Worker) pushAll(ctx context.Context, row sqlc.ClaimNotificationRow, d delivery, log *slog.Logger) ([]deviceResult, error) {
	ttl := programEventTTL
	if row.EventType == eventTrainerReply {
		ttl = trainerReplyTTL
	}
	notifications := make([]apns.Notification, len(d.devices))
	for i, device := range d.devices {
		payload, err := d.push.payload(row.EventType, device.Locale)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errRender, err)
		}
		notifications[i] = apns.Notification{
			Environment: device.ApnsEnvironment,
			DeviceToken: device.PushToken,
			ID:          pgconv.FromPGUUID(row.ID).String(),
			Expiration:  row.CreatedAt.Add(ttl),
			Payload:     payload,
		}
	}

	results := make([]deviceResult, len(d.devices))
	var wg sync.WaitGroup
	for i := range notifications {
		results[i].device = d.devices[i]
		wg.Add(1)
		go func(result *deviceResult, n apns.Notification) {
			defer wg.Done()
			deviceLog := log.With("device_id", pgconv.FromPGUUID(result.device.ID))
			defer func() {
				if r := recover(); r != nil {
					deviceLog.Error("push panicked", "panic", panicDetail(r))
					result.verdict, result.reason = verdictPanic, "panic"
				}
			}()
			res, err := w.push.Push(ctx, n)
			var transport *apns.TransportError
			switch {
			case errors.As(err, &transport):
				result.verdict, result.reason = verdictNoAnswer, "apns network error"
				if transport.Timeout {
					result.reason = "apns timeout"
				}
				deviceLog.Warn("apns did not answer", "error", err)
			case err != nil:
				// The request could not be made, so nothing was sent: our setup is at fault.
				result.verdict, result.reason = verdictMisconfigured, "apns request not sent"
				deviceLog.Error("apns request not sent", "error", err)
			default:
				result.verdict, result.reason = classify(result.device, res)
			}
		}(&results[i], notifications[i])
	}
	wg.Wait()
	return results, nil
}

// sendPush sends to the client's devices and decides what that means for the row. Telegram
// gets the event instead only when APNs refused it because of our settings and no device
// may have received it: one event must not arrive twice through two channels.
func (w *Worker) sendPush(ctx context.Context, row sqlc.ClaimNotificationRow, d delivery, log *slog.Logger) outcome {
	now := w.now()
	if now.Before(w.pushPausedUntil) {
		return paused("apns paused", w.pushPausedUntil.Sub(now))
	}
	results, err := w.pushAll(ctx, row, d, log)
	if err != nil {
		log.Error("notification render failed", "error", err)
		return broken(row, "render error")
	}

	var dead []deviceResult
	reasons := map[verdict]string{}
	for _, r := range results {
		reasons[r.verdict] = r.reason
		switch r.verdict {
		case verdictDead:
			dead = append(dead, r)
		case verdictMisconfigured:
			log.Error("apns rejected the notification, check the APNs settings", "reason", r.reason)
		}
	}
	has := func(v verdict) bool {
		_, ok := reasons[v]
		return ok
	}
	if has(verdictAccepted) {
		return outcome{status: statusSent, channel: channelPush, dead: dead}
	}

	var out outcome
	switch {
	case has(verdictMisconfigured):
		// With our settings in doubt no device is deleted.
		if has(verdictNoAnswer) || has(verdictServerError) || has(verdictPanic) {
			out = retry(row, reasons[verdictMisconfigured])
		} else {
			out = w.telegramInstead(ctx, row, d, reasons[verdictMisconfigured])
		}
	case has(verdictPanic):
		out = broken(row, "panic")
		out.dead = dead
	case has(verdictServerError):
		out = outcome{status: statusRetry, reason: reasons[verdictServerError], delay: apnsServerErrorDelay, dead: dead}
	case has(verdictNoAnswer):
		out = retry(row, reasons[verdictNoAnswer])
		out.dead = dead
	case has(verdictRetry):
		out = retry(row, reasons[verdictRetry])
		out.dead = dead
	default:
		// Every token is dead. Once they are deleted the next attempt can go to Telegram,
		// so it runs at once.
		out = outcome{status: statusRetry, reason: reasonDeadToken, dead: dead}
	}
	if has(verdictNoAnswer) {
		out.pushPause = unreachablePause
	}
	return out
}

// telegramInstead sends the event to Telegram while APNs refuses it. A refusal by Telegram
// does not end the row: the devices are still there once the settings are fixed.
func (w *Worker) telegramInstead(ctx context.Context, row sqlc.ClaimNotificationRow, d delivery, reason string) outcome {
	if w.sender == nil || !d.hasTelegram {
		return retry(row, reason)
	}
	out := w.sendTelegram(ctx, row, d)
	if out.status == statusFailed {
		return retry(row, out.reason)
	}
	return out
}

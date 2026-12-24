package telegramnotify

import "github.com/google/uuid"

// OpenInAppLabel is the button under a notification that leads to the app.
const OpenInAppLabel = "Открыть в приложении"

// LinkButton is a button under a message that opens a web address.
type LinkButton struct {
	Text string
	URL  string
}

// ArenaURL is the address that opens a leaderboard in the app. base is APP_LINK_BASE_URL.
func ArenaURL(base string, leaderboardID uuid.UUID) string {
	return base + "/open/arena/" + leaderboardID.String()
}

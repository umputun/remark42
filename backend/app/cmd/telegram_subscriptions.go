package cmd

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/go-pkgz/auth/v2/provider"

	"github.com/umputun/remark42/backend/app/notify"
	"github.com/umputun/remark42/backend/app/providers"
)

// telegramReceivers returns the receivers of the bot's updates: the notify service when notifications are wanted,
// and the sign-in handler when there is one, given the updates without the notify service's subscriptions
func telegramReceivers(tg *notify.Telegram, notifyWanted bool, telegramAuth *provider.TelegramHandler) []providers.TGUpdatesReceiver {
	res := make([]providers.TGUpdatesReceiver, 0, 2)
	if notifyWanted {
		res = append(res, tg)
	}
	if telegramAuth != nil {
		var authReceiver providers.TGUpdatesReceiver = telegramAuth
		if notifyWanted {
			// a reader's subscription to notifications is the notify service's, which answers it
			authReceiver = withoutSubscriptions{TGUpdatesReceiver: telegramAuth, isSubscription: tg.IsSubscriptionToken}
		}
		res = append(res, authReceiver)
	}
	return res
}

// withoutSubscriptions passes Telegram updates on to the sign-in handler without the /start messages of
// subscriptions to notifications. The sign-in and the notifications can share one bot, and each is given every
// update; the sign-in answers a /start whose token it doesn't know as a failed sign-in, so a reader who subscribed
// would get that answer beside the subscription's own
type withoutSubscriptions struct {
	providers.TGUpdatesReceiver
	isSubscription func(token string) bool
}

// ProcessUpdate passes the update on with the subscription messages left out. Everything else in the update is
// passed as it came, and an update that can't be read is passed whole, for the receiver to report
func (w withoutSubscriptions) ProcessUpdate(ctx context.Context, textUpdate string) error {
	var update map[string]json.RawMessage
	var items []json.RawMessage
	if json.Unmarshal([]byte(textUpdate), &update) != nil || json.Unmarshal(update["result"], &items) != nil {
		return w.TGUpdatesReceiver.ProcessUpdate(ctx, textUpdate)
	}
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		var msg struct {
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
		}
		if json.Unmarshal(item, &msg) == nil {
			if f := strings.Fields(msg.Message.Text); len(f) == 2 && f[0] == "/start" && w.isSubscription(f[1]) {
				continue
			}
		}
		kept = append(kept, item)
	}
	if len(kept) == len(items) {
		return w.TGUpdatesReceiver.ProcessUpdate(ctx, textUpdate)
	}
	result, err := json.Marshal(kept)
	if err != nil {
		return w.TGUpdatesReceiver.ProcessUpdate(ctx, textUpdate)
	}
	update["result"] = result
	filtered, err := json.Marshal(update)
	if err != nil {
		return w.TGUpdatesReceiver.ProcessUpdate(ctx, textUpdate)
	}
	return w.TGUpdatesReceiver.ProcessUpdate(ctx, string(filtered))
}

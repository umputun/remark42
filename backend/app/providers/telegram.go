package providers

// Both Telegram auth and notifications need to receive messages received by Telegram bot in the loop,
// and below is the implementation of such loop which dispatched received events to both receivers,
// so that they could work at the same time.

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	log "github.com/go-pkgz/lgr"
)

type tgRequester interface {
	Request(ctx context.Context, method string, b []byte, data any) error
}

// TGUpdatesReceiver used to dispatch telegram updates to multiple receivers
type TGUpdatesReceiver interface {
	fmt.Stringer
	ProcessUpdate(ctx context.Context, textUpdate string) error
}

// DispatchTelegramUpdates dispatches telegram updates to provided list of receivers
// Blocks caller
func DispatchTelegramUpdates(ctx context.Context, requester tgRequester, receivers []TGUpdatesReceiver, period time.Duration) {
	// identifier of the first update to be requested.
	// should be equal to LastSeenUpdateID + 1
	// See https://core.telegram.org/bots/api#getupdates
	var updateOffset int

	processUpdatedTicker := time.NewTicker(period)
	for {
		select {
		case <-ctx.Done():
			processUpdatedTicker.Stop()
			return
		case <-processUpdatedTicker.C:
			url := `getUpdates?allowed_updates=["message"]`
			if updateOffset != 0 {
				url += fmt.Sprintf("&offset=%d", updateOffset)
			}

			var batch json.RawMessage
			err := requester.Request(ctx, url, nil, &batch)
			if err != nil {
				log.Printf("[WARN] failed to fetch updates: %v", err)
				continue
			}

			// only the update ids are read here, and the receivers get the batch as it came: a chat id can need
			// more than 32 bits, so decoding whole updates into int fields fails on a 32-bit platform
			var ids struct {
				Result []struct {
					UpdateID int `json:"update_id"`
				} `json:"result"`
			}
			if err := json.Unmarshal(batch, &ids); err != nil {
				log.Printf("[WARN] failed to decode updates: %v", err)
				continue
			}
			for _, u := range ids.Result {
				if u.UpdateID >= updateOffset {
					updateOffset = u.UpdateID + 1
				}
			}

			for _, r := range receivers {
				e := r.ProcessUpdate(ctx, string(batch))
				if e != nil {
					log.Printf("[ERROR] failure from destination %s on processing telegram update %v", r, e)
				}
			}
		}
	}
}

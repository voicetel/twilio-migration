package migrate

import (
	"context"

	voiceml "github.com/voicetel/voiceml-go-sdk"
)

// allPages collects the items of a VoiceML list: first, then every page its
// next link leads to. split returns a page's items and its pagination links.
func allPages[L, T any](ctx context.Context, pager messagingPager, first *L, split func(*L) ([]T, voiceml.PageLinks)) ([]T, error) {
	var out []T
	for page := first; ; {
		items, links := split(page)
		out = append(out, items...)

		next := new(L)
		more, err := pager.NextPage(ctx, links, next)
		if err != nil {
			return nil, err
		}
		if !more {
			return out, nil
		}
		page = next
	}
}

// completeList adapts allPages to the results of a list call, so that the call
// can be passed inline: completeList(ctx, pager, split)(dst.ListX(ctx, params)).
func completeList[L, T any](ctx context.Context, pager messagingPager, split func(*L) ([]T, voiceml.PageLinks)) func(*L, error) ([]T, error) {
	return func(first *L, err error) ([]T, error) {
		if err != nil {
			return nil, err
		}
		return allPages(ctx, pager, first, split)
	}
}

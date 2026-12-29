package variables

import (
	"errors"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// DemandNames selects the folder only when it exists. An unreadable
// registry or an inaccessible folder must not fall back to another account.
func DemandNames(registry interface {
	List() ([]ws1.Variable, error)
},
) ([]string, error) {
	items, err := registry.List()
	if err != nil {
		return nil, errors.New("the computer registry is unavailable")
	}
	var key, folder bool
	for _, item := range items {
		switch item.Name {
		case clisupport.DemandKey:
			key = true
		case clisupport.DemandFolder:
			folder = true
		}
	}
	if !key {
		return nil, errors.New("add YANDEX_SEARCH_API_KEY under My Computer → What it can do → Variables, allow searchapi.api.cloud.yandex.net, or provide a Wordstat table. Never paste the key in chat")
	}
	if folder {
		return []string{clisupport.DemandKey, clisupport.DemandFolder}, nil
	}
	return []string{clisupport.DemandKey}, nil
}

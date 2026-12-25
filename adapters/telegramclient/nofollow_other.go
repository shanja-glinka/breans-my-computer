//go:build !unix

package telegramclient

// openNoFollow is zero on platforms without O_NOFOLLOW; the private folder mode is then the only guard.
const openNoFollow = 0

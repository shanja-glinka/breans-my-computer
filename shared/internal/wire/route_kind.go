package wire

import "strings"

// RouteKind classifies a provider route by its connection identity: an
// explicit stored connection, the platform resource, a user's own key or a
// user's own machine (IMPL-050). It is the single owner of these prefixes.
type RouteKind int

// Route kinds. RouteExplicit is any identity without a reserved prefix.
const (
	RouteExplicit RouteKind = iota
	RoutePlatform
	RouteOwnKey
	RoutePersonal
)

// Reserved connection identity prefixes of synthetic routes; none is a UUID.
const (
	PlatformConnectionPrefix = "platform:"
	PersonalConnectionPrefix = "personal:"
)

// RouteKindOf classifies a route connection identity.
func RouteKindOf(connectionID string) RouteKind {
	switch {
	case strings.HasPrefix(connectionID, PlatformConnectionPrefix):
		return RoutePlatform
	case strings.HasPrefix(connectionID, OwnKeyConnectionPrefix):
		return RouteOwnKey
	case strings.HasPrefix(connectionID, PersonalConnectionPrefix):
		return RoutePersonal
	}
	return RouteExplicit
}

// OwnResource reports a route funded by the requester's own resource (own key
// or own machine); such a send spends no D-66 product credits.
func (k RouteKind) OwnResource() bool { return k == RouteOwnKey || k == RoutePersonal }

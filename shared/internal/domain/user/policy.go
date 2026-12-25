package user

import "strings"

// AccessPolicy is the configurable admission policy of decision D-26. It is
// the single owner of the bootstrap administrator list; application code asks
// it and never re-implements the check. Sign-in trusts the identity provider:
// any address the provider verified signs in (D-97, clarified 26.10.2026), and
// participation is granted only by an administrator's admission. The zero
// value names no administrator.
type AccessPolicy struct {
	bootstrapAdmins map[string]struct{}
}

// NewAccessPolicy builds a policy from configuration values. Emails are
// normalised to lower case; blank entries are ignored.
func NewAccessPolicy(bootstrapAdminEmails []string) AccessPolicy {
	return AccessPolicy{bootstrapAdmins: toSet(bootstrapAdminEmails, NormalizeEmail)}
}

// IsBootstrapAdmin reports whether the address is configured to receive the
// administrator role on its first sign-in. The role is granted only when the
// identity provider also owns the address ([ProviderOwnsEmail]); [New]
// combines both answers.
func (p AccessPolicy) IsBootstrapAdmin(email string) bool {
	_, ok := p.bootstrapAdmins[NormalizeEmail(email)]
	return ok
}

// Provider names the identity provider that verified a sign-in. The zero
// value is an unknown provider that owns no address.
type Provider string

// Identity providers. ProviderGoogle is Google Sign-In; ProviderDev is the
// development bypass of D-30, which is never enabled in a public deployment.
//
// Sign in with Apple (D-97) is not implemented yet. When it lands it adds
// ProviderApple, which owns only the addresses Apple itself issues:
// privaterelay.appleid.com (the hidden address), icloud.com, me.com and
// mac.com. Another address that Apple verified is not Apple-owned, exactly
// like a non-Gmail address of a consumer Google account.
const (
	ProviderGoogle Provider = "google"
	ProviderDev    Provider = "dev"
)

// ProviderOwnsEmail reports whether the provider that verified email also
// owns the mailbox, so that the address cannot have been registered by
// someone other than its current holder (D-97, clarified 26.10.2026). Only
// then may a bootstrap address of D-26 receive the administrator role.
//
// For Google the mailbox is owned on gmail.com and googlemail.com, and for a
// Google Workspace account whose ID token carries hostedDomain (the "hd"
// claim) equal to the address's domain. The development bypass owns every
// address it is given: it checks nothing by design and anyone using it may
// claim any address anyway. An unknown provider owns nothing.
func ProviderOwnsEmail(provider Provider, email, hostedDomain string) bool {
	_, domain, ok := strings.Cut(NormalizeEmail(email), "@")
	if !ok || domain == "" {
		return false
	}
	switch provider {
	case ProviderGoogle:
		// Google itself owns the consumer mailboxes on gmail.com and googlemail.com.
		if domain == "gmail.com" || domain == "googlemail.com" {
			return true
		}
		return strings.ToLower(strings.TrimSpace(hostedDomain)) == domain
	case ProviderDev:
		return true
	default:
		return false
	}
}

// toSet normalises each value and collects the non-empty results.
func toSet(values []string, normalize func(string) string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, v := range values {
		if n := strings.TrimSpace(normalize(v)); n != "" {
			set[n] = struct{}{}
		}
	}
	return set
}

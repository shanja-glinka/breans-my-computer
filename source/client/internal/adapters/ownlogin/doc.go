// Package ownlogin implements the credential ports for a personal worker on
// its owner's own computer (IMPL-050 owner model 4): the provider CLI runs as
// the current user with the owner's existing Codex/Claude login, so there is
// no sealed vault, login copy or platform login flow. Shared platform hosts
// never use it; they keep the isolated agent user and their login folder (D-92 item 9).
package ownlogin

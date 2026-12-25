package main

import (
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// The transfer client of this program streams the files of helper results (D-221 item 5).
var _ hostworker.HelperFileSender = (*hostclient.WorkFiles)(nil)

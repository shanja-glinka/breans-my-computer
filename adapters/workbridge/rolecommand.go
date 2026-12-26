package workbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// roleCommandTimeout bounds the consent lookup separately from the command's execution time.
const roleCommandTimeout = 5 * time.Second

// RoleCommand asks Core for the current decision over the signed host route.
func (b *Bridge) RoleCommand(ctx context.Context, body workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, roleCommandTimeout)
	defer cancel()
	path := fmt.Sprintf(workbridgev1.HostRoleCommandPathFormat, url.PathEscape(b.host))
	var response workbridgev1.RoleCommandResponse
	err := b.client.Post(ctx, path, hostv1.RouteClass, workbridgev1.HostRoleCommandRequest{Header: wire.V1(), RoleCommandBody: body}, &response)
	if err != nil {
		// A typed not-found response denies access to a Work. Only a missing route enables compatibility.
		if status, ok := errors.AsType[*machinehttp.StatusError](err); ok && status.Status == http.StatusNotFound {
			return workbridgev1.RoleCommandResponse{}, workstate.ErrRoleCommandRouteMissing
		}
		return workbridgev1.RoleCommandResponse{}, fmt.Errorf("check role command consent: %w", err)
	}
	return response, nil
}

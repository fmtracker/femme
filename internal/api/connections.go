package api

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/connections"
	"github.com/fmtracker/femme/internal/db"
)

// The accounts at other services that a user connected.
func (s *Server) connectionRoutes(router gin.IRoutes) {
	router.GET("/v1/me/connections", s.handle(listConnections))
	router.POST("/v1/me/connections/:service/authorize", s.handle(authorizeConnection))
	router.POST("/v1/me/connections/:service", s.handle(connect))
	router.PATCH("/v1/me/connections/:service", s.handle(changeConnection))
	router.DELETE("/v1/me/connections/:service", s.handle(disconnect))
}

const maxConnectsPerHour = 30

type connection struct {
	Service     string  `json:"service"`
	AccountName string  `json:"account_name"`
	AccountUrl  *string `json:"account_url"`
	ClientID    string  `json:"client_id"`
	Shown       bool    `json:"shown"`
	Scrobbles   bool    `json:"scrobbles"`
	Expired     bool    `json:"expired"`
	CheckedAt   *int64  `json:"checked_at"`
	CreatedAt   int64   `json:"created_at"`
}

type connectable struct {
	Service     connections.Service `json:"service"`
	Available   bool                `json:"available"`
	RedirectURI *string             `json:"redirect_uri"`
	CanScrobble bool                `json:"can_scrobble"`
	Connection  *connection         `json:"connection"`
}

// listConnections has every service that can be connected here, or was.
func listConnections(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	made, err := r.App.Queries().ConnectionsList(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	var answer struct {
		Services []connectable `json:"services"`
	}
	available := connections.Available(r.App)
	for _, service := range connections.Services {
		item := connectable{Service: service, Available: available, CanScrobble: connections.AboutOf(r.App, service).PlaysPath != ""}
		if i := slices.IndexFunc(made, func(one db.ConnectionsListRow) bool { return one.Service == string(service) }); i >= 0 {
			item.Connection = new(connection(made[i]))
		}
		if available {
			item.RedirectURI = new(connections.ReturnURL(r.App, service))
		}
		if available || item.Connection != nil {
			answer.Services = append(answer.Services, item)
		}
	}
	return r.JSON(http.StatusOK, answer)
}

// connectionCaller returns who asks and the service of the path. When the request may not proceed it
// answers itself and returns nil.
func (r *Request) connectionCaller() (*auth.Identity, connections.Service, error) {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return nil, "", err
	}
	service := connections.Service(r.Param("service"))
	if !slices.Contains(connections.Services, service) {
		return nil, "", r.Fail(CodeNotFound, "no such service")
	}
	return caller, service, nil
}

func authorizeConnection(r *Request) error {
	caller, service, err := r.connectionCaller()
	if caller == nil {
		return err
	}
	if !connections.Available(r.App) {
		return r.Fail(CodeNotFound, "this service cannot be connected here")
	}
	if !r.App.Values().Connections {
		return r.TurnedOff("new connections")
	}
	var body struct {
		ClientID string `json:"client_id"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected client_id")
	}
	if !connections.ValidClientID(service, body.ClientID) {
		return r.Fail(CodeInvalidRequest, "this is not the client id of an app at the service")
	}
	paused, err := connections.Paused(r.Ctx, r.App, service, body.ClientID)
	if err != nil {
		return err
	}
	if paused {
		return r.Fail(CodeUnavailable, "the service takes no requests of this app for now, try again later")
	}
	attempts, err := auth.Hit(r.Ctx, r.App.Queries(), fmt.Sprintf("connect:%d", caller.UserID), 60*60)
	if err != nil {
		return err
	}
	if attempts > maxConnectsPerHour {
		return r.Fail(CodeRateLimited, "too many attempts, try again later")
	}
	var answer struct {
		RedirectTo string `json:"redirect_to"`
	}
	if answer.RedirectTo, err = connections.Start(r.Ctx, r.App, caller.UserID, service, body.ClientID); err != nil {
		return err
	}
	return r.JSON(http.StatusOK, answer)
}

func connect(r *Request) error {
	caller, service, err := r.connectionCaller()
	if caller == nil {
		return err
	}
	if !connections.Available(r.App) {
		return r.Fail(CodeNotFound, "this service cannot be connected here")
	}
	if !r.App.Values().Connections {
		return r.TurnedOff("new connections")
	}
	var body struct {
		Code  string `json:"code"`
		State string `json:"state"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected code and state")
	}
	outcome, err := connections.Finish(r.Ctx, r.App, caller.UserID, service, body.State, body.Code)
	if err != nil {
		return err
	}
	switch outcome {
	case connections.Stale:
		return r.Fail(CodeConflict, "this took too long or was started elsewhere, connect again")
	case connections.NotAllowed:
		return r.Fail(CodeForbidden, "the service does not let this account connect")
	case connections.Unavailable:
		return r.Fail(CodeUnavailable, "the service did not answer as expected, try again later")
	}
	r.Status(http.StatusNoContent)
	return nil
}

func changeConnection(r *Request) error {
	caller, service, err := r.connectionCaller()
	if caller == nil {
		return err
	}
	var body struct {
		Shown     *bool `json:"shown"`
		Scrobbles *bool `json:"scrobbles"`
	}
	if !r.Parse(&body) || body.Shown == nil && body.Scrobbles == nil {
		return r.Fail(CodeInvalidRequest, "expected shown or scrobbles")
	}
	if body.Scrobbles != nil && *body.Scrobbles && connections.AboutOf(r.App, service).PlaysPath == "" {
		return r.Fail(CodeInvalidRequest, "this service has no plays")
	}
	// What was played while it was off stays out.
	changed, err := r.App.Queries().ConnectionsChange(r.Ctx, db.ConnectionsChangeParams{
		Shown: body.Shown, Scrobbles: body.Scrobbles, Now: time.Now().UnixMilli(), UserID: caller.UserID, Service: string(service),
	})
	if err != nil {
		return err
	}
	if changed != 1 {
		return r.Fail(CodeNotFound, "not connected")
	}
	r.Status(http.StatusNoContent)
	return nil
}

// disconnect keeps the plays it brought: `DELETE /v1/scrobbles?source=connection` removes those.
func disconnect(r *Request) error {
	caller, service, err := r.connectionCaller()
	if caller == nil {
		return err
	}
	if err := r.App.Queries().ConnectionsDelete(r.Ctx, db.ConnectionsDeleteParams{UserID: caller.UserID, Service: string(service)}); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

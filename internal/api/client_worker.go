package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gastownhall/gascity/internal/api/genclient"
	"github.com/gastownhall/gascity/internal/mail"
)

// WorkerClient is the typed client of a city's worker routes
// (/v0/city/{cityName}/worker/*), served only on the supervisor's worker
// listener. A box session reaches that listener through its reverse tunnel
// (GC_WORKER_API) and presents its own bearer (GC_WORKER_TOKEN) on every call;
// every route acts on the bearer's session alone. It never falls back to
// anything: an error is the answer.
type WorkerClient struct {
	cw       *genclient.ClientWithResponses
	baseURL  string
	cityName string
	bearer   string
	initErr  error
}

// workerClientTimeout bounds one worker call. The routes act on one session
// row, so a call that takes longer is a dead tunnel or a wedged supervisor.
const workerClientTimeout = 30 * time.Second

// NewWorkerClient returns the worker client for the city cityName at the
// worker listener baseURL, authenticating as bearer.
func NewWorkerClient(baseURL, cityName, bearer string) *WorkerClient {
	return NewWorkerClientWithHTTPClient(baseURL, cityName, bearer, &http.Client{Timeout: workerClientTimeout})
}

// NewWorkerClientWithHTTPClient is NewWorkerClient over the caller's HTTP
// client.
func NewWorkerClientWithHTTPClient(baseURL, cityName, bearer string, hc *http.Client) *WorkerClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	c := &WorkerClient{baseURL: baseURL, cityName: strings.TrimSpace(cityName), bearer: strings.TrimSpace(bearer)}
	cw, err := genclient.NewClientWithResponses(baseURL, genclient.WithHTTPClient(hc))
	if err != nil {
		c.initErr = &WorkerError{Kind: WorkerUnreachable, URL: baseURL, Detail: err.Error()}
		return c
	}
	c.cw = cw
	return c
}

// URL is the worker listener the client calls.
func (c *WorkerClient) URL() string { return c.baseURL }

// WorkerErrorKind classifies a WorkerError.
type WorkerErrorKind int

const (
	// WorkerUnreachable: no answer from the worker listener (the tunnel is
	// down, nothing listens, or the call timed out). Nothing is known to
	// have been done.
	WorkerUnreachable WorkerErrorKind = iota + 1
	// WorkerUnauthorized: the listener refused the bearer (401
	// worker-unauthorized): forged, for another city, or for an incarnation
	// of the session that is gone. Nothing was done.
	WorkerUnauthorized
	// WorkerRefused: the session's row refused the operation (409
	// worker-refused). Nothing was done; Detail says why.
	WorkerRefused
	// WorkerNotServed: the URL answered, but not as a worker listener of
	// this city (404): the tunnel reaches the wrong port, or the city is not
	// served there.
	WorkerNotServed
	// WorkerFailed: any other answer, a server failure included.
	WorkerFailed
)

// WorkerError is every error a WorkerClient call returns. Its message names
// the listener and the cause; it never carries the bearer.
type WorkerError struct {
	Kind   WorkerErrorKind
	URL    string
	Status int
	Detail string
}

// Error names the cause, so a CLI can print it as is.
func (e *WorkerError) Error() string {
	switch e.Kind {
	case WorkerUnreachable:
		return fmt.Sprintf("worker API at %s unreachable: is the ssh -R tunnel to the worker listener up? (%s)", e.URL, e.Detail)
	case WorkerUnauthorized:
		return fmt.Sprintf("worker API at %s rejected this session's bearer (GC_WORKER_TOKEN; worker-unauthorized): %s", e.URL, e.Detail)
	case WorkerRefused:
		return e.Detail
	case WorkerNotServed:
		return fmt.Sprintf("worker API at %s does not serve this city's worker routes (404): is the tunnel forwarding to the supervisor's worker listener ([supervisor] worker_port), and does the supervisor run this city? (%s)", e.URL, e.Detail)
	default:
		if e.Status != 0 {
			return fmt.Sprintf("worker API at %s answered %d: %s", e.URL, e.Status, e.Detail)
		}
		return fmt.Sprintf("worker API at %s: %s", e.URL, e.Detail)
	}
}

// IsWorkerError reports whether err is a WorkerError of kind.
func IsWorkerError(err error, kind WorkerErrorKind) bool {
	var we *WorkerError
	return errors.As(err, &we) && we.Kind == kind
}

// WorkerSelf is the caller's own session as the worker listener reads it.
type WorkerSelf struct {
	SessionID      string
	SessionName    string
	Template       string
	Generation     int64
	DrainPending   bool
	ReconcilerMode string
}

// WorkerOpResult is a worker drain-ack or restart request's answer: the line
// the matching gc command prints and the warnings it reported.
type WorkerOpResult struct {
	SessionID string
	Status    string
	Message   string
	Warnings  []string
}

// Self reads the caller's own session (GET .../worker/self).
func (c *WorkerClient) Self(ctx context.Context) (WorkerSelf, error) {
	if err := c.ready(); err != nil {
		return WorkerSelf{}, err
	}
	resp, err := c.cw.WorkerSelfWithResponse(ctx, c.cityName, &genclient.WorkerSelfParams{Authorization: c.authorization()})
	if err := c.check(resp, err); err != nil {
		return WorkerSelf{}, err
	}
	if resp.JSON200 == nil {
		return WorkerSelf{}, c.emptyBody(resp.StatusCode())
	}
	b := resp.JSON200
	return WorkerSelf{
		SessionID:      b.SessionId,
		SessionName:    b.SessionName,
		Template:       b.Template,
		Generation:     b.Generation,
		DrainPending:   b.DrainPending,
		ReconcilerMode: string(b.ReconcilerMode),
	}, nil
}

// SendMail sends mail from the caller's session (POST .../worker/mail); the
// server binds the sender to the bearer's session.
func (c *WorkerClient) SendMail(ctx context.Context, to, subject, body string) (mail.Message, error) {
	if err := c.ready(); err != nil {
		return mail.Message{}, err
	}
	req := genclient.WorkerSendMailJSONRequestBody{To: to, Subject: subject}
	if body != "" {
		req.Body = &body
	}
	resp, err := c.cw.WorkerSendMailWithResponse(ctx, c.cityName, &genclient.WorkerSendMailParams{XGCRequest: "true", Authorization: c.authorization()}, req)
	if err := c.check(resp, err); err != nil {
		return mail.Message{}, err
	}
	if resp.JSON200 == nil {
		return mail.Message{}, c.emptyBody(resp.StatusCode())
	}
	return mailMessageFromGen(*resp.JSON200), nil
}

// DrainAck acknowledges the caller's own drain (POST .../worker/drain-ack),
// fenced to instanceToken.
func (c *WorkerClient) DrainAck(ctx context.Context, instanceToken string) (WorkerOpResult, error) {
	if err := c.ready(); err != nil {
		return WorkerOpResult{}, err
	}
	resp, err := c.cw.WorkerDrainAckWithResponse(ctx, c.cityName, &genclient.WorkerDrainAckParams{XGCRequest: "true", Authorization: c.authorization()},
		genclient.WorkerDrainAckJSONRequestBody{InstanceToken: instanceToken})
	if err := c.check(resp, err); err != nil {
		return WorkerOpResult{}, err
	}
	if resp.JSON200 == nil {
		return WorkerOpResult{}, c.emptyBody(resp.StatusCode())
	}
	return workerOpResultFromGen(*resp.JSON200), nil
}

// RequestRestart records the caller's own restart request (POST
// .../worker/request-restart), fenced to instanceToken.
func (c *WorkerClient) RequestRestart(ctx context.Context, instanceToken string) (WorkerOpResult, error) {
	if err := c.ready(); err != nil {
		return WorkerOpResult{}, err
	}
	resp, err := c.cw.WorkerRequestRestartWithResponse(ctx, c.cityName, &genclient.WorkerRequestRestartParams{XGCRequest: "true", Authorization: c.authorization()},
		genclient.WorkerRequestRestartJSONRequestBody{InstanceToken: instanceToken})
	if err := c.check(resp, err); err != nil {
		return WorkerOpResult{}, err
	}
	if resp.JSON200 == nil {
		return WorkerOpResult{}, c.emptyBody(resp.StatusCode())
	}
	return workerOpResultFromGen(*resp.JSON200), nil
}

// ClaimStamp records beadID as the caller's current claim (POST
// .../worker/claim-stamp); an empty beadID clears it. changed is false when
// the row already recorded it.
func (c *WorkerClient) ClaimStamp(ctx context.Context, beadID string) (changed bool, err error) {
	if err := c.ready(); err != nil {
		return false, err
	}
	resp, err := c.cw.WorkerClaimStampWithResponse(ctx, c.cityName, &genclient.WorkerClaimStampParams{XGCRequest: "true", Authorization: c.authorization()},
		genclient.WorkerClaimStampJSONRequestBody{BeadId: beadID})
	if err := c.check(resp, err); err != nil {
		return false, err
	}
	if resp.JSON200 == nil {
		return false, c.emptyBody(resp.StatusCode())
	}
	return resp.JSON200.Changed, nil
}

func workerOpResultFromGen(b genclient.WorkerOpBody) WorkerOpResult {
	out := WorkerOpResult{SessionID: b.SessionId, Status: b.Status, Message: b.Message}
	if b.Warnings != nil {
		out.Warnings = append(out.Warnings, (*b.Warnings)...)
	}
	return out
}

// ready reports a client that cannot call: a malformed URL, no city or no
// bearer.
func (c *WorkerClient) ready() error {
	switch {
	case c.initErr != nil:
		return c.initErr
	case c.cityName == "":
		return &WorkerError{Kind: WorkerFailed, URL: c.baseURL, Detail: "no city name to address the worker routes with (GC_WORKER_CITY)"}
	case c.bearer == "":
		return &WorkerError{Kind: WorkerUnauthorized, URL: c.baseURL, Detail: "no worker bearer (GC_WORKER_TOKEN is empty)"}
	}
	return nil
}

func (c *WorkerClient) authorization() *string {
	h := "Bearer " + c.bearer
	return &h
}

// check maps a generated call's (resp, err) onto a WorkerError, or nil for a
// 2xx answer.
func (c *WorkerClient) check(resp interface{ StatusCode() int }, transportErr error) error {
	if transportErr != nil {
		return &WorkerError{Kind: WorkerUnreachable, URL: c.baseURL, Detail: transportErr.Error()}
	}
	if resp == nil || isNil(resp) {
		return &WorkerError{Kind: WorkerUnreachable, URL: c.baseURL, Detail: "no response"}
	}
	status := resp.StatusCode()
	if status >= 200 && status < 300 {
		return nil
	}
	detail := http.StatusText(status)
	if pd := pdOf(resp); pd != nil {
		switch {
		case pd.Detail != nil && *pd.Detail != "":
			detail = *pd.Detail
		case pd.Title != nil && *pd.Title != "":
			detail = *pd.Title
		}
	}
	kind := WorkerFailed
	switch status {
	case http.StatusUnauthorized:
		kind = WorkerUnauthorized
	case http.StatusConflict:
		kind = WorkerRefused
	case http.StatusNotFound:
		kind = WorkerNotServed
	}
	return &WorkerError{Kind: kind, URL: c.baseURL, Status: status, Detail: detail}
}

func (c *WorkerClient) emptyBody(status int) error {
	return &WorkerError{Kind: WorkerFailed, URL: c.baseURL, Status: status, Detail: "the answer carried no body"}
}

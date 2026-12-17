package api

import (
	"context"
	"errors"
	"net/http"
	"path"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/gastownhall/gascity/internal/api/apierr"
	"github.com/gastownhall/gascity/internal/beads"
	"github.com/gastownhall/gascity/internal/connect/workerbearer"
	"github.com/gastownhall/gascity/internal/mail"
	"github.com/gastownhall/gascity/internal/session"
)

// The worker routes serve a session running off the controller's host (a
// box reached over ssh): a handful of operations scoped to the caller's own
// session row, authenticated by its worker bearer
// (workerbearer.Verify). They are served only on the supervisor's worker
// listener (WorkerHandler), which serves nothing else; the main listener,
// which trusts loopback, answers them 404 (Handler). Every handler acts on
// the bearer's session alone: no body field or path segment names a
// session.

// workerRouteTail is the tail every worker route registers under, after
// /v0/city/{cityName}.
const workerRouteTail = "/worker"

// workerOperationPathPrefix is the registered path prefix of every worker
// operation, as Huma reports an operation's Path.
const workerOperationPathPrefix = cityScopePrefix + workerRouteTail + "/"

// ErrWorkerOpRefused wraps a WorkerSessionHost operation that the session's
// row refused, nothing done: the worker route answers 409 worker-refused
// with the error's text. Any other error is a failure to act (500).
var ErrWorkerOpRefused = errors.New("refused")

// WorkerSessionHost is the optional State extension the worker routes run a
// session's own drain-ack and restart request through, and read the
// controller's reconciler mode from. The controller implements it over the
// same code `gc runtime drain-ack` and `gc runtime request-restart` run, with
// its own stores, its latched mode and its in-process wake in place of the
// controller socket. A State without it answers those routes 503.
type WorkerSessionHost interface {
	// WorkerReconcilerMode names the session reconciler the controller
	// latched: config.SessionReconcilerV2 or config.SessionReconcilerLegacy.
	WorkerReconcilerMode() string
	// WorkerDrainAck acknowledges the session's drain as the session itself
	// (`gc runtime drain-ack` with no target), fenced to req.InstanceToken.
	WorkerDrainAck(ctx context.Context, req WorkerSessionRequest) (WorkerOpOutcome, error)
	// WorkerRequestRestart records the session's own restart request
	// (`gc runtime request-restart`), fenced to req.InstanceToken.
	WorkerRequestRestart(ctx context.Context, req WorkerSessionRequest) (WorkerOpOutcome, error)
}

// WorkerSessionRequest names the session a worker operation acts on, as its
// bearer and row identify it. InstanceToken is the caller's
// GC_INSTANCE_TOKEN, a capability: never logged or echoed.
type WorkerSessionRequest struct {
	SessionID     string
	SessionName   string
	InstanceToken string
}

// WorkerOpOutcome is what a WorkerSessionHost operation reports on success:
// the line its CLI prints and the warnings it wrote along the way.
type WorkerOpOutcome struct {
	Message  string
	Warnings []string
}

// --- wire types ---

// WorkerAuth is the bearer header every worker route input embeds. It is
// declared optional so a request without it reaches the handler and is
// refused 401 worker-unauthorized, not 422.
type WorkerAuth struct {
	Authorization string `header:"Authorization" required:"false" doc:"Required: Bearer <worker bearer>: the session's own credential, gcb1.<session id>.<generation>.<mac>, minted by the controller for the session's current incarnation (GC_WORKER_TOKEN in a box session). The route acts on that session alone. A request without it is 401 worker-unauthorized."`
}

// WorkerSelfInput is the input for GET /v0/city/{cityName}/worker/self.
type WorkerSelfInput struct {
	CityScope
	WorkerAuth
}

// WorkerSelfBody describes the caller's own session.
type WorkerSelfBody struct {
	SessionID      string `json:"session_id" doc:"The session bead id the bearer names."`
	SessionName    string `json:"session_name" doc:"The session's runtime session name."`
	Template       string `json:"template" doc:"The session's agent template."`
	Generation     int64  `json:"generation" doc:"The row's generation, which the bearer is bound to."`
	DrainPending   bool   `json:"drain_pending" doc:"The row says draining: the read gc hook --claim's drain fence makes."`
	ReconcilerMode string `json:"reconciler_mode" enum:"v2,legacy" doc:"The session reconciler the city's controller latched."`
}

// WorkerSelfOutput is the response for GET .../worker/self.
type WorkerSelfOutput struct {
	Body WorkerSelfBody
}

// WorkerMailSendInput is the input for POST .../worker/mail.
type WorkerMailSendInput struct {
	CityScope
	WorkerAuth
	IdempotencyKey string `header:"Idempotency-Key" required:"false" doc:"Idempotency key for safe retries, scoped to the caller's session."`
	Body           struct {
		Rig     string `json:"rig,omitempty" doc:"Rig name."`
		To      string `json:"to" doc:"Recipient name." minLength:"1"`
		Subject string `json:"subject" doc:"Message subject; empty sends a message with no subject line, as gc mail send <to> <body> does."`
		Body    string `json:"body,omitempty" doc:"Message body."`
	}
}

// WorkerInstanceTokenInput is the input for the worker routes fenced to the
// caller's incarnation (drain-ack, request-restart).
type WorkerInstanceTokenInput struct {
	CityScope
	WorkerAuth
	Body struct {
		InstanceToken string `json:"instance_token" minLength:"1" doc:"The caller's GC_INSTANCE_TOKEN. The operation runs only while the session row records it."`
	}
}

// WorkerOpBody is the response body of a worker operation run through the
// controller.
type WorkerOpBody struct {
	SessionID string   `json:"session_id" doc:"The session the operation acted on."`
	Status    string   `json:"status" doc:"acknowledged (drain-ack) or requested (request-restart)."`
	Message   string   `json:"message" doc:"The line the matching gc command prints."`
	Warnings  []string `json:"warnings,omitempty" doc:"Warnings the operation reported; the operation still took effect."`
}

// WorkerOpOutput is the response for the worker drain-ack and
// request-restart routes.
type WorkerOpOutput struct {
	Body WorkerOpBody
}

// WorkerClaimStampInput is the input for POST .../worker/claim-stamp.
type WorkerClaimStampInput struct {
	CityScope
	WorkerAuth
	Body struct {
		BeadID string `json:"bead_id" doc:"The work bead the session now runs; empty clears the stamp."`
	}
}

// WorkerClaimStampOutput is the response for POST .../worker/claim-stamp.
type WorkerClaimStampOutput struct {
	Body struct {
		SessionID string `json:"session_id" doc:"The session whose row was stamped."`
		BeadID    string `json:"bead_id" doc:"The claim the row now records; empty when cleared."`
		Changed   bool   `json:"changed" doc:"False when the row already recorded this claim and nothing was written."`
	}
}

// --- registration and listener filtering ---

// registerWorkerRoutes registers the worker routes. They are reachable only
// through WorkerHandler: Handler answers them 404.
func (sm *SupervisorMux) registerWorkerRoutes() {
	mutationErrors := []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable}
	cityRegister(sm, huma.Operation{
		OperationID: "worker-self",
		Method:      http.MethodGet,
		Path:        workerRouteTail + "/self",
		Summary:     "Describe the caller's own session (worker listener only)",
		Description: "Reads the session row the bearer names: its identity, its generation, whether it is draining, and the controller's reconciler mode. " + workerListenerDoc,
		Errors:      []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusServiceUnavailable},
	}, (*Server).humaHandleWorkerSelf)
	cityRegister(sm, huma.Operation{
		OperationID: "worker-send-mail",
		Method:      http.MethodPost,
		Path:        workerRouteTail + "/mail",
		Summary:     "Send mail as the caller's session (worker listener only)",
		Description: "Sends mail as POST /mail does, from the bearer's session's own mail address; the body names no sender. " + workerListenerDoc,
		Errors:      mutationErrors,
	}, (*Server).humaHandleWorkerMailSend)
	cityRegister(sm, huma.Operation{
		OperationID: "worker-drain-ack",
		Method:      http.MethodPost,
		Path:        workerRouteTail + "/drain-ack",
		Summary:     "Acknowledge the caller's own drain (worker listener only)",
		Description: "Runs `gc runtime drain-ack` for the bearer's session, as the session: refused unless instance_token is the row's. " + workerListenerDoc,
		Errors:      mutationErrors,
	}, (*Server).humaHandleWorkerDrainAck)
	cityRegister(sm, huma.Operation{
		OperationID: "worker-request-restart",
		Method:      http.MethodPost,
		Path:        workerRouteTail + "/request-restart",
		Summary:     "Request a fresh restart of the caller's own session (worker listener only)",
		Description: "Runs `gc runtime request-restart` for the bearer's session, fenced to instance_token. " + workerListenerDoc,
		Errors:      mutationErrors,
	}, (*Server).humaHandleWorkerRequestRestart)
	cityRegister(sm, huma.Operation{
		OperationID: "worker-claim-stamp",
		Method:      http.MethodPost,
		Path:        workerRouteTail + "/claim-stamp",
		Summary:     "Stamp the caller's own current claim (worker listener only)",
		Description: "Records bead_id as the bearer's session's current claim, the session-row stamp gc hook --claim makes; an empty bead_id clears it. " + workerListenerDoc,
		Errors:      mutationErrors,
	}, (*Server).humaHandleWorkerClaimStamp)
}

// workerListenerDoc is the common tail of every worker operation's
// description.
const workerListenerDoc = "Served only on the supervisor's worker listener ([supervisor] worker_port, default 8373), never on the main API listener, and only with the session's worker bearer: a missing, forged or stale bearer (its row gone, closed, or at another generation) is 401 worker-unauthorized."

// isWorkerRoutePath reports whether p, an escaped request path, is under a
// city's worker routes: /v0/city/<one segment>/worker/... with no dot
// segments.
func isWorkerRoutePath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/v0/city/")
	if !ok {
		return false
	}
	i := strings.IndexByte(rest, '/')
	if i <= 0 {
		return false
	}
	return strings.HasPrefix(rest[i:], workerRouteTail+"/") && path.Clean(p) == p
}

// refuseWorkerRoutes answers 404 for a worker route on a listener that is not
// the worker listener, and serves everything else.
func refuseWorkerRoutes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isWorkerRoutePath(r.URL.EscapedPath()) || isWorkerRoutePath(r.URL.Path) {
			problemWorkerRouteNotHere.writeTo(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// workerRoutesOnly serves the worker routes and answers everything else 404.
func workerRoutesOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isWorkerRoutePath(r.URL.EscapedPath()) {
			problemNotOnWorkerListener.writeTo(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// WorkerHandler returns the worker listener's handler: the worker routes and
// nothing else, each authenticated by the session's worker bearer, never by
// the caller's address. It carries no Host, CORS, read-auth or write-auth
// gate: the bearer is the whole of its admission. Serve it on a listener of
// its own, never on the main API listener.
func (sm *SupervisorMux) WorkerHandler() http.Handler {
	audit := requestAuditConfig{recorder: sm.supervisorEventRecorder()}
	return withLogging(withRecovery(withRequestID(workerRoutesOnly(http.HandlerFunc(sm.ServeHTTP)))), audit)
}

// isWorkerOperation reports whether op is a worker route.
func isWorkerOperation(op *huma.Operation) bool {
	return op != nil && strings.HasPrefix(op.Path, workerOperationPathPrefix)
}

// --- authentication ---

// workerCaller is the session a verified worker bearer names, as one read
// of its row saw it.
type workerCaller struct {
	store beads.SessionStore
	rec   session.RecordedIncarnation
	info  session.Info
}

// authenticateWorker verifies the bearer in the Authorization header and
// reads the session row it names: the row must exist, be open and record the
// bearer's generation. Every refusal is 401 worker-unauthorized.
func (s *Server) authenticateWorker(authorization string) (workerCaller, error) {
	scheme, token, ok := strings.Cut(strings.TrimSpace(authorization), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return workerCaller{}, apierr.WorkerUnauthorized.Msg("unauthorized: an Authorization: Bearer <worker bearer> header is required")
	}
	id, gen, err := workerbearer.Verify(s.state.CityPath(), s.state.CityName(), token)
	switch {
	case errors.Is(err, workerbearer.ErrUnauthorized):
		return workerCaller{}, apierr.WorkerUnauthorized.Msg("unauthorized: " + err.Error())
	case err != nil:
		return workerCaller{}, apierr.Internal.Msg("internal: verifying the worker bearer: " + err.Error())
	}
	store := s.state.Stores().Sessions()
	if store == (beads.SessionStore{}) {
		return workerCaller{}, apierr.ServiceUnavailable.Msg("no bead store configured")
	}
	rec, info, err := session.NewStore(store).ReadIncarnation(id)
	switch {
	case errors.Is(err, beads.ErrNotFound) || errors.Is(err, session.ErrSessionNotFound):
		return workerCaller{}, apierr.WorkerUnauthorized.Msg("unauthorized: session " + id + " does not exist")
	case err != nil:
		return workerCaller{}, humaStoreError(err)
	case rec.Closed:
		return workerCaller{}, apierr.WorkerUnauthorized.Msg("unauthorized: session " + id + " is closed")
	case rec.Generation != int64(gen):
		return workerCaller{}, apierr.WorkerUnauthorized.Msg("unauthorized: session " + id + " has restarted since this bearer was minted; this pane is stale")
	}
	return workerCaller{store: store, rec: rec, info: info}, nil
}

// workerHost returns the State's WorkerSessionHost, or a 503.
func (s *Server) workerHost() (WorkerSessionHost, error) {
	host, ok := s.state.(WorkerSessionHost)
	if !ok {
		return nil, apierr.ServiceUnavailable.Msg("unavailable: this API serves no controller to run worker operations through")
	}
	return host, nil
}

// workerOpError maps a WorkerSessionHost error onto the wire.
func workerOpError(err error) error {
	if errors.Is(err, ErrWorkerOpRefused) {
		return apierr.WorkerRefused.Msg(err.Error())
	}
	return apierr.Internal.Msg("internal: " + err.Error())
}

// --- handlers ---

func (s *Server) humaHandleWorkerSelf(_ context.Context, input *WorkerSelfInput) (*WorkerSelfOutput, error) {
	caller, err := s.authenticateWorker(input.Authorization)
	if err != nil {
		return nil, err
	}
	host, err := s.workerHost()
	if err != nil {
		return nil, err
	}
	out := &WorkerSelfOutput{}
	out.Body = WorkerSelfBody{
		SessionID:      caller.rec.ID,
		SessionName:    caller.info.SessionName,
		Template:       caller.info.Template,
		Generation:     caller.rec.Generation,
		DrainPending:   caller.info.State == session.StateDraining,
		ReconcilerMode: host.WorkerReconcilerMode(),
	}
	return out, nil
}

func (s *Server) humaHandleWorkerMailSend(ctx context.Context, input *WorkerMailSendInput) (*IndexOutput[mail.Message], error) {
	caller, err := s.authenticateWorker(input.Authorization)
	if err != nil {
		return nil, err
	}
	from := session.MailboxAddressFromInfo(caller.info)
	if from == "" {
		return nil, apierr.WorkerRefused.Msg("refused: session " + caller.rec.ID + " has no mail address")
	}
	// The idempotency scope carries the session, so one session's key never
	// replays another's send.
	return s.sendMailAs(ctx, from, input.Body.To, input.Body.Subject, input.Body.Body, input.Body.Rig,
		"/v0/worker/mail:"+caller.rec.ID, input.IdempotencyKey, input.Body)
}

func (s *Server) humaHandleWorkerDrainAck(ctx context.Context, input *WorkerInstanceTokenInput) (*WorkerOpOutput, error) {
	caller, err := s.authenticateWorker(input.Authorization)
	if err != nil {
		return nil, err
	}
	// The fence is checked here for both reconcilers: legacy's drain-ack
	// itself reads no token.
	if !caller.rec.TokenMatches(input.Body.InstanceToken) {
		return nil, apierr.WorkerRefused.Msg("refused: instance_token does not match session " + caller.rec.ID + ": it has been restarted since this pane started; nothing acknowledged")
	}
	host, err := s.workerHost()
	if err != nil {
		return nil, err
	}
	res, err := host.WorkerDrainAck(ctx, WorkerSessionRequest{SessionID: caller.rec.ID, SessionName: caller.info.SessionName, InstanceToken: input.Body.InstanceToken})
	if err != nil {
		return nil, workerOpError(err)
	}
	return &WorkerOpOutput{Body: WorkerOpBody{SessionID: caller.rec.ID, Status: "acknowledged", Message: res.Message, Warnings: res.Warnings}}, nil
}

func (s *Server) humaHandleWorkerRequestRestart(ctx context.Context, input *WorkerInstanceTokenInput) (*WorkerOpOutput, error) {
	caller, err := s.authenticateWorker(input.Authorization)
	if err != nil {
		return nil, err
	}
	host, err := s.workerHost()
	if err != nil {
		return nil, err
	}
	res, err := host.WorkerRequestRestart(ctx, WorkerSessionRequest{SessionID: caller.rec.ID, SessionName: caller.info.SessionName, InstanceToken: input.Body.InstanceToken})
	if err != nil {
		return nil, workerOpError(err)
	}
	return &WorkerOpOutput{Body: WorkerOpBody{SessionID: caller.rec.ID, Status: "requested", Message: res.Message, Warnings: res.Warnings}}, nil
}

func (s *Server) humaHandleWorkerClaimStamp(_ context.Context, input *WorkerClaimStampInput) (*WorkerClaimStampOutput, error) {
	caller, err := s.authenticateWorker(input.Authorization)
	if err != nil {
		return nil, err
	}
	beadID := strings.TrimSpace(input.Body.BeadID)
	changed, err := session.NewStore(caller.store).SetCurrentClaim(caller.rec.ID, beadID)
	if err != nil {
		return nil, humaStoreError(err)
	}
	out := &WorkerClaimStampOutput{}
	out.Body.SessionID = caller.rec.ID
	out.Body.BeadID = beadID
	out.Body.Changed = changed
	return out, nil
}

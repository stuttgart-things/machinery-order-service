// Package grpcapi is the service's gRPC API (api/proto/order/v1, #24). It
// calls the same service layer as the REST API (internal/api): validation
// and rendering at intake, visibility (ADR 0001), auto-merge rules (ADR 0002),
// teardown (ADR 0003) and approval (ADR 0007). The watch hangs on the same Hub.
//
// Auth is the REST API's: a ZITADEL bearer token in the "authorization"
// metadata, checked against the same configuration. Health
// (grpc.health.v1) and reflection need none.
package grpcapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/api"
	"github.com/stuttgart-things/machinery-order-service/internal/lifetime"
)

// Server implements orderv1.OrderServiceServer on top of api.Server.
type Server struct {
	orderv1.UnimplementedOrderServiceServer
	API *api.Server
}

// New returns a gRPC server with the order service, health and reflection,
// and the auth interceptors.
func New(a *api.Server) *grpc.Server {
	s := &Server{API: a}
	g := grpc.NewServer(grpc.ChainUnaryInterceptor(s.unaryAuth), grpc.ChainStreamInterceptor(s.streamAuth))
	orderv1.RegisterOrderServiceServer(g, s)
	hs := health.NewServer()
	hs.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	hs.SetServingStatus(orderv1.OrderService_ServiceDesc.ServiceName, healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(g, hs)
	reflection.Register(g)
	return g
}

type callerKey struct{}

// needsAuth reports whether the method is the order service's: health and
// reflection are open.
func needsAuth(fullMethod string) bool {
	return strings.HasPrefix(fullMethod, "/"+orderv1.OrderService_ServiceDesc.ServiceName+"/")
}

// authenticate checks the "authorization" metadata the way the REST API
// checks the header and puts the caller into the context.
func (s *Server) authenticate(ctx context.Context, fullMethod string) (context.Context, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, fullMethod, nil)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get("authorization"); len(v) > 0 {
			r.Header.Set("Authorization", v[0])
		}
	}
	c, code, err := s.API.Identify(r, false)
	if err != nil {
		slog.Info("grpc auth refused", "method", fullMethod, "status", code, "error", err)
		return nil, status.Error(httpCode(code), err.Error())
	}
	return context.WithValue(ctx, callerKey{}, c), nil
}

func (s *Server) unaryAuth(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if !needsAuth(info.FullMethod) {
		return handler(ctx, req)
	}
	ctx, err := s.authenticate(ctx, info.FullMethod)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

type authedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (a authedStream) Context() context.Context { return a.ctx }

func (s *Server) streamAuth(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if !needsAuth(info.FullMethod) {
		return handler(srv, ss)
	}
	ctx, err := s.authenticate(ss.Context(), info.FullMethod)
	if err != nil {
		return err
	}
	return handler(srv, authedStream{ServerStream: ss, ctx: ctx})
}

func caller(ctx context.Context) *api.Caller {
	if c, ok := ctx.Value(callerKey{}).(*api.Caller); ok {
		return c
	}
	return &api.Caller{}
}

// httpCode maps the REST API's status to a gRPC code.
func httpCode(code int) codes.Code {
	switch code {
	case http.StatusBadRequest:
		return codes.InvalidArgument
	case http.StatusUnauthorized:
		return codes.Unauthenticated
	case http.StatusForbidden:
		return codes.PermissionDenied
	case http.StatusNotFound:
		return codes.NotFound
	case http.StatusConflict:
		return codes.FailedPrecondition
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return codes.Unavailable
	case http.StatusNotImplemented:
		return codes.Unimplemented
	}
	if code/100 == 4 {
		return codes.InvalidArgument
	}
	return codes.Internal
}

// result turns the REST API's (status, body) into the order or a gRPC error.
// A 400 carries claim-machinery-api's fields as BadRequest field violations;
// a 409 for an order that moved since it was read is Aborted.
func result(code int, body any, withRendered bool) (*orderv1.Order, error) {
	if o, ok := body.(*v1alpha1.Order); ok && code/100 == 2 {
		return toOrder(o, withRendered), nil
	}
	e, _ := body.(api.ErrorResponse)
	c := httpCode(code)
	if code == http.StatusConflict && e.Error == api.ErrChanged {
		c = codes.Aborted
	}
	st := status.New(c, e.Error)
	if len(e.Fields) > 0 {
		br := &errdetails.BadRequest{}
		keys := make([]string, 0, len(e.Fields))
		for k := range e.Fields {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			br.FieldViolations = append(br.FieldViolations, &errdetails.BadRequest_FieldViolation{Field: k, Description: e.Fields[k]})
		}
		if d, err := st.WithDetails(br); err == nil {
			st = d
		}
	}
	return nil, st.Err()
}

// CreateOrder implements orderv1.OrderServiceServer.
func (s *Server) CreateOrder(ctx context.Context, req *orderv1.CreateOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	code, body := s.API.Create(ctx, c, api.CreateRequest{
		Template: req.GetTemplate(), ManagementCluster: req.GetManagementCluster(),
		Parameters: req.GetParameters().AsMap(), Reason: req.GetReason(), AutoMerge: req.GetAutoMerge(),
		Lifetime: req.GetLifetime(),
	})
	return result(code, s.API.ForCaller(c, body), true)
}

// GetOrder implements orderv1.OrderServiceServer.
func (s *Server) GetOrder(ctx context.Context, req *orderv1.GetOrderRequest) (*orderv1.Order, error) {
	o, err := s.API.Get(ctx, req.GetId())
	if apierrors.IsNotFound(err) || (err == nil && !s.API.MaySee(caller(ctx), o)) {
		return nil, status.Error(codes.NotFound, "order not found")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return toOrder(api.ForAudience(o, s.API.SeesPlatform(caller(ctx))), true), nil
}

// filter is the REST API's filter for the request.
func (s *Server) filter(ctx context.Context, c *api.Caller, f *orderv1.OrderFilter) (api.Filter, error) {
	out := api.Filter{Phase: f.GetPhase(), Cluster: f.GetCluster(), Visible: s.API.VisibleTo(c), All: f.GetAll(), Platform: s.API.SeesPlatform(c)}
	if f.GetMine() {
		if c.Ref == "" {
			return out, status.Error(codes.InvalidArgument, "mine needs a login (auth is off)")
		}
		out.RequestedBy = c.Ref
	}
	if f.GetTeam() {
		team, ok := s.API.TeamOrders(c)
		if !ok {
			return out, status.Error(codes.InvalidArgument, "team needs a login (auth is off)")
		}
		out.Team = team
	}
	if f.GetApprovable() {
		a, err := s.API.Approvable(ctx, c)
		if err != nil {
			return out, status.Error(codes.Internal, err.Error())
		}
		out.Approvable = a
	}
	return out, nil
}

// ListOrders implements orderv1.OrderServiceServer.
func (s *Server) ListOrders(ctx context.Context, req *orderv1.ListOrdersRequest) (*orderv1.ListOrdersResponse, error) {
	f, err := s.filter(ctx, caller(ctx), req.GetFilter())
	if err != nil {
		return nil, err
	}
	items, err := s.API.List(ctx, f)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := &orderv1.ListOrdersResponse{Orders: make([]*orderv1.Order, 0, len(items))}
	for i := range items {
		out.Orders = append(out.Orders, toOrder(api.ForAudience(&items[i], f.Platform), false))
	}
	return out, nil
}

// WatchOrders implements orderv1.OrderServiceServer: the REST watch's
// Watcher (api.Server.Watch, #90).
func (s *Server) WatchOrders(req *orderv1.WatchOrdersRequest, stream grpc.ServerStreamingServer[orderv1.OrderEvent]) error {
	ctx := stream.Context()
	c := caller(ctx)
	f, err := s.filter(ctx, c, req.GetFilter())
	if err != nil {
		return err
	}
	w, err := s.API.Watch(ctx, c, f, api.WatchOptions{
		OrderID: req.GetOrderId(), UntilPhases: req.GetUntilPhases(),
		SendInitial: req.GetSendInitial(), ResourceVersion: req.GetResourceVersion(),
	})
	switch {
	case errors.Is(err, api.ErrWatchUnavailable):
		return status.Error(codes.Unavailable, err.Error())
	case errors.Is(err, api.ErrOrderNotFound):
		return status.Error(codes.NotFound, err.Error())
	case err != nil:
		return status.Error(codes.Internal, err.Error())
	}
	defer w.Close()
	send := func(e api.Event) error {
		out := &orderv1.OrderEvent{Type: e.Type}
		if e.Order != nil {
			out.Order = toOrder(e.Order, false)
		}
		return stream.Send(out)
	}
	for _, e := range w.Initial() {
		if err := send(e); err != nil {
			return err
		}
	}
	if w.Ended() {
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case e, ok := <-w.Events():
			if !ok {
				return status.Error(codes.Unavailable, "watch closed")
			}
			e, ok, end := w.Next(e)
			if ok {
				if err := send(e); err != nil {
					return err
				}
			}
			if end {
				return nil
			}
		}
	}
}

// CancelOrder implements orderv1.OrderServiceServer.
func (s *Server) CancelOrder(ctx context.Context, req *orderv1.CancelOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	code, body := s.API.Cancel(ctx, c, req.GetId(), req.GetResourceVersion())
	return result(code, s.API.ForCaller(c, body), false)
}

// TeardownOrder implements orderv1.OrderServiceServer.
func (s *Server) TeardownOrder(ctx context.Context, req *orderv1.TeardownOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	code, body := s.API.Teardown(ctx, c, req.GetId(), api.TeardownRequest{
		Reason: req.GetReason(), AutoMerge: req.GetAutoMerge(), ResourceVersion: req.GetResourceVersion(),
	})
	return result(code, s.API.ForCaller(c, body), false)
}

// DismissOrder implements orderv1.OrderServiceServer.
func (s *Server) DismissOrder(ctx context.Context, req *orderv1.DismissOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	code, body := s.API.Dismiss(ctx, c, req.GetId(), api.DismissRequest{
		ResourceVersion: req.GetResourceVersion(), Reason: req.GetReason(),
	})
	return result(code, s.API.ForCaller(c, body), false)
}

// ApproveOrder implements orderv1.OrderServiceServer.
func (s *Server) ApproveOrder(ctx context.Context, req *orderv1.ApproveOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	code, body := s.API.Approve(ctx, c, req.GetId(), api.ApproveRequest{
		Comment: req.GetComment(), ResourceVersion: req.GetResourceVersion(),
	})
	return result(code, s.API.ForCaller(c, body), false)
}

// RejectOrder implements orderv1.OrderServiceServer.
func (s *Server) RejectOrder(ctx context.Context, req *orderv1.RejectOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	code, body := s.API.Reject(ctx, c, req.GetId(), api.RejectRequest{
		Reason: req.GetReason(), ResourceVersion: req.GetResourceVersion(),
	})
	return result(code, s.API.ForCaller(c, body), false)
}

// ExtendOrder implements orderv1.OrderServiceServer.
func (s *Server) ExtendOrder(ctx context.Context, req *orderv1.ExtendOrderRequest) (*orderv1.Order, error) {
	c := caller(ctx)
	r := api.ExtendRequest{Lifetime: req.GetLifetime(), ResourceVersion: req.GetResourceVersion()}
	if req.GetUntil() != nil {
		u := req.GetUntil().AsTime()
		r.Until = &u
	}
	code, body := s.API.Extend(ctx, c, req.GetId(), r)
	return result(code, s.API.ForCaller(c, body), false)
}

// ListMessages implements orderv1.OrderServiceServer.
func (s *Server) ListMessages(ctx context.Context, req *orderv1.ListMessagesRequest) (*orderv1.ListMessagesResponse, error) {
	ms, err := s.API.Messages(ctx, caller(ctx), req.GetView(), req.GetUnreadOnly())
	switch {
	case errors.Is(err, api.ErrNotAdmin):
		return nil, status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, api.ErrBadView):
		return nil, status.Error(codes.InvalidArgument, err.Error())
	case err != nil:
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := &orderv1.ListMessagesResponse{}
	for _, m := range ms {
		out.Messages = append(out.Messages, toMessage(m))
	}
	return out, nil
}

// MarkMessageRead implements orderv1.OrderServiceServer.
func (s *Server) MarkMessageRead(ctx context.Context, req *orderv1.MarkMessageReadRequest) (*orderv1.Message, error) {
	m, code, err := s.API.MarkRead(ctx, caller(ctx), req.GetId())
	if err != nil {
		return nil, status.Error(httpCode(code), err.Error())
	}
	return toMessage(m), nil
}

func toMessage(m api.InboxMessage) *orderv1.Message {
	return &orderv1.Message{
		Id: m.ID, OrderId: m.OrderID, Recipient: m.Recipient, RequestedBy: m.RequestedBy, Phase: m.Phase,
		Title: m.Title, Text: m.Text, Severity: m.Severity, Url: m.URL, Time: timestamppb.New(m.Time), Read: m.Read, Done: m.Done,
	}
}

// ListManagementClusters implements orderv1.OrderServiceServer.
func (s *Server) ListManagementClusters(ctx context.Context, _ *orderv1.ListManagementClustersRequest) (*orderv1.ListManagementClustersResponse, error) {
	cs, err := s.API.Clusters(ctx, caller(ctx))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := &orderv1.ListManagementClustersResponse{}
	for _, c := range cs {
		mc := &orderv1.ManagementCluster{
			Name: c.Name, Lab: c.Lab, Cordoned: c.Cordoned, Repository: c.Repository, OrdersPath: c.OrdersPath,
			Ready: c.Ready, ReadyMessage: c.ReadyMessage, AllowedKinds: c.AllowedKinds,
			OrderRoles: c.OrderRoles, PlacementPriority: c.PlacementPriority, Open: c.Open,
		}
		if am := c.AutoMerge; am != nil {
			mc.AutoMergeMethod = am.Method
			for _, r := range am.Rules {
				pr := &orderv1.AutoMergeRule{
					Name: r.Name, Users: r.Users, Groups: r.Groups, Templates: r.Templates,
					Parameters: lists(r.Parameters), ParameterPrefixes: lists(r.ParameterPrefixes),
				}
				for _, a := range r.Actions {
					pr.Actions = append(pr.Actions, string(a))
				}
				mc.AutoMergeRules = append(mc.AutoMergeRules, pr)
			}
		}
		if ap := c.Approval; ap != nil {
			mc.ApprovalMethod = ap.Method
			for _, r := range ap.Rules {
				mc.ApprovalRules = append(mc.ApprovalRules, &orderv1.ApprovalRule{Name: r.Name, Users: r.Users, Groups: r.Groups, Templates: r.Templates})
			}
		}
		mc.Lifetime = lifetimePolicy(c.Lifetime)
		for _, p := range c.Capacity {
			mc.Capacity = append(mc.Capacity, &orderv1.CapacityPool{
				Name: p.Name, Templates: p.Templates, Parameters: p.Parameters,
				Total: quantities(p.Total), Used: quantities(p.Used), Free: quantities(p.Free),
				Waiting: int32(p.Waiting), WhenFull: p.WhenFull, MaxWait: dur(&p.MaxWait), Ready: p.Ready, Message: p.Message,
			})
		}
		out.Clusters = append(out.Clusters, mc)
	}
	return out, nil
}

func dur(d *metav1.Duration) string {
	if d == nil {
		return ""
	}
	return lifetime.Format(d.Duration)
}

func quantities(r v1alpha1.Resources) map[string]string {
	if len(r) == 0 {
		return nil
	}
	out := make(map[string]string, len(r))
	for n, q := range r {
		out[n] = q.String()
	}
	return out
}

func lifetimePolicy(l *v1alpha1.Lifetime) *orderv1.LifetimePolicy {
	if l == nil {
		return nil
	}
	p := &orderv1.LifetimePolicy{Default: dur(l.Default), Max: dur(l.Max), WarnBefore: dur(l.WarnBefore)}
	for _, r := range l.Rules {
		p.Rules = append(p.Rules, &orderv1.LifetimeRule{
			Name: r.Name, Users: r.Users, Groups: r.Groups, Templates: r.Templates, Parameters: r.Parameters, Default: dur(r.Default), Max: dur(r.Max),
		})
	}
	return p
}

func lists(m map[string][]string) map[string]*orderv1.StringList {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]*orderv1.StringList, len(m))
	for k, v := range m {
		out[k] = &orderv1.StringList{Values: v}
	}
	return out
}

// toStruct decodes a JSON object; nil when there is none or it is not one.
func toStruct(raw *runtime.RawExtension) *structpb.Struct {
	if raw == nil || len(raw.Raw) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw.Raw, &m); err != nil {
		return nil
	}
	s, err := structpb.NewStruct(m)
	if err != nil {
		return nil
	}
	return s
}

func ts(t *metav1.Time) *timestamppb.Timestamp {
	if t == nil || t.IsZero() {
		return nil
	}
	return timestamppb.New(t.Time)
}

func pullRequest(d *v1alpha1.DeliveryStatus) *orderv1.PullRequest {
	if d == nil || d.PullRequest == nil {
		return nil
	}
	return &orderv1.PullRequest{Number: int32(d.PullRequest.Number), Url: d.PullRequest.URL, State: d.PullRequest.State, MergeSha: d.MergeSHA}
}

// toOrder flattens o; the rendered files only with withRendered.
func toOrder(o *v1alpha1.Order, withRendered bool) *orderv1.Order {
	out := &orderv1.Order{
		Id: o.Name, ResourceVersion: o.ResourceVersion, CreatedAt: ts(&o.CreationTimestamp),
		Template: o.Spec.Template, ManagementCluster: o.Spec.Placement.ManagementCluster, PlacedBy: o.Spec.Placement.PlacedBy,
		Parameters: toStruct(o.Spec.Parameters), RequestedBy: o.Spec.RequestedBy,
		RequestedByGroups: o.Spec.RequestedByGroups, Reason: o.Spec.Reason, Cancel: o.Spec.Cancel,
		Phase: string(o.Status.Phase), Message: o.Status.Message,
		PullRequest: pullRequest(o.Status.Delivery), Files: o.Status.Files,
	}
	if am := o.Spec.AutoMerge; am != nil {
		out.AutoMergeRule = am.Rule
	}
	out.Decision = decision(o.Spec.Decision)
	out.ExpiresAt = ts(o.ExpiresAt())
	if lt := o.Spec.Lifetime; lt != nil {
		pl := &orderv1.Lifetime{
			Requested: lifetime.Format(lt.Requested.Duration), Source: lt.Source, Rule: lt.Rule,
			ExpiresAt: ts(&lt.ExpiresAt), Limit: ts(lt.Limit),
		}
		for _, x := range lt.Extensions {
			pl.Extensions = append(pl.Extensions, &orderv1.LifetimeExtension{By: x.By, At: ts(&x.At), From: ts(&x.From), To: ts(&x.To)})
		}
		out.Lifetime = pl
	}
	if c := o.Status.Capacity; c != nil {
		out.Capacity = &orderv1.Capacity{
			Pool: c.Pool, Demand: quantities(c.Demand), WaitingSince: ts(c.WaitingSince), Deadline: ts(c.Deadline),
			Position: int32(c.Position), Reason: c.Reason, AdmittedAt: ts(c.AdmittedAt),
		}
	}
	if t := o.Spec.Teardown; t != nil {
		td := &orderv1.Teardown{Attempt: int32(t.Attempt), RequestedBy: t.RequestedBy, Reason: t.Reason}
		if t.AutoMerge != nil {
			td.AutoMergeRule = t.AutoMerge.Rule
		}
		td.Decision = decision(t.Decision)
		if st := o.Status.Teardown; st != nil && st.Attempt == t.Attempt {
			td.Outcome = st.Outcome
			td.PullRequest = pullRequest(st.Delivery)
		}
		out.Teardown = td
	}
	if x := o.Status.XRRef; x != nil {
		out.XrRef = &orderv1.XRRef{ApiVersion: x.APIVersion, Kind: x.Kind, Name: x.Name, Namespace: x.Namespace}
	}
	if l := o.Status.Live; l != nil {
		out.Live = &orderv1.Live{
			Found: l.Found, Ready: l.Ready, StatusMessage: l.StatusMessage, Address: l.Address, Info: l.Info,
			ObservedAt: ts(l.ObservedAt), LastSeenAt: ts(l.LastSeenAt),
		}
	}
	if u := o.Status.Usage; u != nil {
		out.Usage = &orderv1.Usage{Text: u.Text, RenderedAt: ts(&u.RenderedAt), Error: u.Error}
		for _, p := range u.Parts {
			out.Usage.Parts = append(out.Usage.Parts, &orderv1.UsagePart{Kind: p.Kind, Title: p.Title, Text: p.Text, Audience: p.Audience})
		}
	}
	for _, h := range o.Status.History {
		out.History = append(out.History, &orderv1.PhaseTransition{Phase: string(h.Phase), Time: ts(&h.Time), Message: h.Message, Event: h.Event})
	}
	for _, c := range o.Status.Conditions {
		out.Conditions = append(out.Conditions, &orderv1.Condition{
			Type: c.Type, Status: string(c.Status), Reason: c.Reason, Message: c.Message, LastTransitionTime: ts(&c.LastTransitionTime),
		})
	}
	if rd := o.EffectiveRendered(); withRendered && rd != nil {
		r := &orderv1.Rendered{Parameters: toStruct(rd.Parameters), RenderedAt: ts(&rd.RenderedAt)}
		for _, f := range rd.Files {
			r.Files = append(r.Files, &orderv1.RenderedFile{Path: f.Path, Content: f.Content})
		}
		out.Rendered = r
	}
	return out
}

func decision(d *v1alpha1.OrderDecision) *orderv1.Decision {
	if d == nil {
		return nil
	}
	return &orderv1.Decision{Decision: d.Decision, By: d.By, At: ts(&d.At), Rule: d.Rule, Comment: d.Comment, CommitSha: d.CommitSHA}
}

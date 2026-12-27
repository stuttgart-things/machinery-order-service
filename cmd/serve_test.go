package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	maschinist "github.com/stuttgart-things/machinery/resourceservice"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	orderv1 "github.com/stuttgart-things/machinery-order-service/api/proto/order/v1"
	"github.com/stuttgart-things/machinery-order-service/api/v1alpha1"
	"github.com/stuttgart-things/machinery-order-service/internal/delivery/githubfake"
	"github.com/stuttgart-things/machinery-order-service/internal/render/rendertest"
)

type machineryServer struct {
	maschinist.UnimplementedResourceServiceServer
	ready bool
}

func (m *machineryServer) GetResourceDetail(_ context.Context, r *maschinist.ResourceDetailRequest) (*maschinist.ResourceStatus, error) {
	if r.Kind == "NativeVsphereVM" && r.Name == "e2e-vm" {
		return &maschinist.ResourceStatus{Name: r.Name, Kind: r.Kind, Ready: m.ready, ConnectionDetails: "10.31.103.42 | started=true, ansibleSucceeded=True"}, nil
	}
	return nil, status.Error(codes.NotFound, "no")
}

// holdPorts opens n listeners on free ports and makes serve's listen use
// them for ":<port>". Picking a free port and closing it again left a gap in
// which another listener or an outgoing connection could take the port;
// serve then stopped at once and the test waited for a /ready that never
// came (#95).
func holdPorts(t *testing.T, n int) []string {
	t.Helper()
	held := map[string]net.Listener{}
	var ports []string
	for range n {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		_, port, _ := net.SplitHostPort(l.Addr().String())
		held[":"+port] = l
		ports = append(ports, port)
	}
	orig := listen
	listen = func(network, addr string) (net.Listener, error) {
		if l, ok := held[addr]; ok {
			delete(held, addr)
			return l, nil
		}
		return orig(network, addr)
	}
	t.Cleanup(func() { listen = orig })
	return ports
}

// TestServe runs the whole service as main does, against envtest, a fake
// GitHub, a fake claim-machinery-api and a fake machinery: an order through
// the REST API ends Ready.
func TestServe(t *testing.T) {
	assets := os.Getenv("KUBEBUILDER_ASSETS")
	if assets == "" {
		t.Skip("KUBEBUILDER_ASSETS not set (task envtest)")
	}
	te := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("..", "config", "crd")}, ErrorIfCRDPathMissing: true, BinaryAssetsDirectory: assets}
	cfg, err := te.Start()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = te.Stop() }()

	// kubeconfig for ctrl.GetConfig.
	kc := clientcmdapi.NewConfig()
	kc.Clusters["e"] = &clientcmdapi.Cluster{Server: cfg.Host, CertificateAuthorityData: cfg.CAData}
	kc.AuthInfos["e"] = &clientcmdapi.AuthInfo{ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData}
	kc.Contexts["e"] = &clientcmdapi.Context{Cluster: "e", AuthInfo: "e"}
	kc.CurrentContext = "e"
	kcPath := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*kc, kcPath); err != nil {
		t.Fatal(err)
	}

	gh := githubfake.New("stuttgart-things", "stuttgart-things", map[string]string{
		"clusters/labda/vsphere/machinery-orders-xrs/kustomization.yaml": "kind: Kustomization\nresources:\n  - keep.yaml\n",
	})
	defer gh.Close()
	fr := &rendertest.Fake{}
	claimAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/api/v1/claim-templates/")
		if strings.HasSuffix(name, "/order") {
			var body struct {
				Parameters map[string]any `json:"parameters"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			out, _ := fr.Render(r.Context(), name, body.Parameters, "")
			_ = json.NewEncoder(w).Encode(map[string]string{"rendered": out})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]any{"name": name}, "spec": map[string]any{"type": "xr-native-vm"}})
	}))
	defer claimAPI.Close()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ms := &machineryServer{}
	gs := grpc.NewServer()
	maschinist.RegisterResourceServiceServer(gs, ms)
	go func() { _ = gs.Serve(lis) }()
	defer gs.Stop()

	// -count=N runs serve N times in this process
	skip := true
	controllerOptions.SkipNameValidation = &skip
	defer func() { controllerOptions.SkipNameValidation = nil }()

	ports := holdPorts(t, 2)
	port, grpcPort := ports[0], ports[1]
	for k, v := range map[string]string{
		"KUBECONFIG": kcPath, "ORDER_NAMESPACE": "default", "PORT": port, "GRPC_PORT": grpcPort, "METRICS_ADDR": "0", "PROBE_ADDR": "0",
		"CLAIM_API_URL": claimAPI.URL, "GITHUB_API_URL": gh.URL, "GITHUB_TOKEN": "t",
		"GITHUB_APP_ID": "", "GITHUB_APP_INSTALLATION_ID": "", "GITHUB_APP_PRIVATE_KEY_FILE": "", "AUTH_OIDC_ISSUER": "",
		"PR_POLL_INTERVAL": "200ms", "LIVE_POLL_INTERVAL": "200ms", "READY_POLL_INTERVAL": "200ms", "BASE_PATH": "/orders",
	} {
		t.Setenv(k, v)
	}

	scheme := runtime.NewScheme()
	_ = v1alpha1.AddToScheme(scheme)
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Create(context.Background(), &v1alpha1.ManagementCluster{
		ObjectMeta: metav1.ObjectMeta{Name: "machinery"},
		Spec: v1alpha1.ManagementClusterSpec{
			GitOps:    v1alpha1.GitOps{OrdersPath: "clusters/labda/vsphere/machinery-orders-xrs"},
			Machinery: &v1alpha1.Machinery{Endpoint: lis.Addr().String(), Insecure: true},
		},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("serve: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("serve did not stop")
		}
	}()

	base := "http://127.0.0.1:" + port + "/orders"
	waitFor(t, "ready", func() bool {
		select {
		case err := <-done:
			// serve stopped early: say why instead of waiting it out
			done <- nil // reported here; lets the deferred stop return
			t.Fatalf("serve stopped before ready: %v", err)
		default:
		}
		// a held port answers the connect even when nothing serves it
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(base + "/ready")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == 200
	})

	body, _ := json.Marshal(map[string]any{"template": "native-vm-labda-vsphere", "managementCluster": "machinery", "parameters": map[string]any{"name": "e2e"}})
	resp, err := http.Post(base+"/api/v1/orders", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var created v1alpha1.Order
	_ = json.NewDecoder(resp.Body).Decode(&created)
	_ = resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("create: %d", resp.StatusCode)
	}

	order := func() v1alpha1.Order {
		var o v1alpha1.Order
		resp, err := http.Get(base + "/api/v1/orders/" + created.Name)
		if err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&o)
			_ = resp.Body.Close()
		}
		return o
	}
	waitFor(t, "PROpen", func() bool { return order().Status.Phase == v1alpha1.PhasePROpen })
	gh.Merge(1)
	waitFor(t, "Building", func() bool { return order().Status.Phase == v1alpha1.PhaseBuilding })
	ms.ready = true
	waitFor(t, "Ready", func() bool { return order().Status.Phase == v1alpha1.PhaseReady })
	if o := order(); o.Status.Live == nil || o.Status.Live.Address != "10.31.103.42" || o.Status.Live.Info["ansibleSucceeded"] != "True" {
		t.Errorf("live %+v", o.Status.Live)
	}
	// #24: the same through gRPC: create, watch until PROpen, see it in REST.
	conn, err := grpc.NewClient("127.0.0.1:"+grpcPort, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	oc := orderv1.NewOrderServiceClient(conn)
	gctx, gcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer gcancel()
	params, _ := structpb.NewStruct(map[string]any{"name": "e2e-grpc"})
	g, err := oc.CreateOrder(gctx, &orderv1.CreateOrderRequest{Template: "native-vm-labda-vsphere", ManagementCluster: "machinery", Parameters: params})
	if err != nil {
		t.Fatalf("gRPC create: %v", err)
	}
	ws, err := oc.WatchOrders(gctx, &orderv1.WatchOrdersRequest{OrderId: g.GetId(), UntilPhases: []string{"PROpen"}})
	if err != nil {
		t.Fatal(err)
	}
	var last *orderv1.OrderEvent
	for {
		ev, err := ws.Recv()
		if err != nil {
			break
		}
		last = ev
	}
	if last == nil || last.GetOrder().GetPhase() != "PROpen" || last.GetOrder().GetPullRequest().GetNumber() != 2 {
		t.Fatalf("gRPC watch ended with %v", last)
	}
	var viaREST v1alpha1.Order
	if resp, err := http.Get(base + "/api/v1/orders/" + g.GetId()); err == nil {
		_ = json.NewDecoder(resp.Body).Decode(&viaREST)
		_ = resp.Body.Close()
	}
	if viaREST.Status.Phase != v1alpha1.PhasePROpen {
		t.Errorf("REST sees the gRPC order as %q", viaREST.Status.Phase)
	}

	resp, err = http.Get(base + "/ui/")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("ui: %v %v", resp, err)
	}
	_ = resp.Body.Close()

	// the template catalog is wired to claim-machinery-api (#51), and only
	// with a token
	resp, err = http.Get(base + "/api/v1/templates")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("templates without a token: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	req, _ := http.NewRequest(http.MethodGet, base+"/api/v1/templates/native-vm", nil)
	req.Header.Set("Authorization", "Bearer t")
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("template: %v %v", resp, err)
	}
	var tmpl map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tmpl)
	_ = resp.Body.Close()
	if cs, _ := tmpl["managementClusters"].([]any); len(cs) != 1 {
		t.Errorf("template: %v", tmpl)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	// 60s: room for the first cache sync on a loaded CI runner (#95)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

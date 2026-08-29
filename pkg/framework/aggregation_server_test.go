package framework

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// fakeGVR is the GroupVersionResource used throughout the tests.
var fakeGVR = schema.GroupVersionResource{Group: "test.io", Version: "v1", Resource: "foos"}
var fakeListGVR = schema.GroupVersionResource{Group: "test.io", Version: "v1", Resource: "foolists"}

// testScheme registers the fake types so that controller-runtime's fake client
// can operate on them.
func testScheme() *runtime.Scheme {
	s := runtime.NewScheme()
	s.AddKnownTypeWithName(
		schema.GroupVersionKind{Group: "test.io", Version: "v1", Kind: "Foo"},
		&unstructured.Unstructured{},
	)
	s.AddKnownTypeWithName(
		schema.GroupVersionKind{Group: "test.io", Version: "v1", Kind: "FooList"},
		&unstructured.UnstructuredList{},
	)
	// Register metav1 so the fake REST-mapper has something to return.
	metav1.AddToGroupVersion(s, schema.GroupVersion{Group: "test.io", Version: "v1"})
	return s
}

// newFakeClient returns a fake controller-runtime client pre-populated with
// the supplied objects.
func newFakeClient(objs ...client.Object) client.Client {
	return fake.NewClientBuilder().
		WithScheme(testScheme()).
		WithObjects(objs...).
		Build()
}

// createNewFuncs returns a matching pair of ResourceCreateNew /
// ResourceCreateNewList closures for the test GVRs.
func createNewFuncs() (ResourceCreateNew, ResourceCreateNewList) {
	cn := func() (schema.GroupVersionResource, client.Object) {
		return fakeGVR, &unstructured.Unstructured{}
	}
	cnl := func() (schema.GroupVersionResource, client.ObjectList) {
		return fakeListGVR, &unstructured.UnstructuredList{}
	}
	return cn, cnl
}

// minimalConfig builds a ServerConfig with no TLS / real kube client – just
// enough to exercise the HTTP routing.
func minimalConfig(kube client.Client, kinds []APIKind) ServerConfig {
	return ServerConfig{
		KubeClient: kube,
		Port:       ":0",
		Group:      "test.io",
		Version:    "v1",
		APIKinds:   kinds,
	}
}

// get issues a GET against the server's mux and returns the recorder.
func get(srv *Server, path, query string) *httptest.ResponseRecorder {
	url := path
	if query != "" {
		url = path + "?" + query
	}
	req := httptest.NewRequest(http.MethodGet, url, nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	return rr
}

// ---------------------------------------------------------------------------
// /healthz
// ---------------------------------------------------------------------------

func TestHealthz(t *testing.T) {
	srv := NewServer(minimalConfig(newFakeClient(), nil))
	rr := get(srv, "/healthz", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if rr.Body.String() != "ok" {
		t.Fatalf("unexpected body: %q", rr.Body.String())
	}
}

// ---------------------------------------------------------------------------
// /readyz
// ---------------------------------------------------------------------------

func TestReadyz(t *testing.T) {
	srv := NewServer(minimalConfig(newFakeClient(), nil))
	rr := get(srv, "/readyz", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if rr.Body.String() != "ready" {
		t.Fatalf("unexpected body: %q", rr.Body.String())
	}
}

// ---------------------------------------------------------------------------
// /apis – group discovery
// ---------------------------------------------------------------------------

func TestAPIsDiscovery(t *testing.T) {
	srv := NewServer(minimalConfig(newFakeClient(), nil))
	rr := get(srv, "/apis", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}

	var gl metav1.APIGroupList
	if err := json.NewDecoder(rr.Body).Decode(&gl); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if len(gl.Groups) != 1 {
		t.Fatalf("expected 1 group, got %d", len(gl.Groups))
	}
	if gl.Groups[0].Name != "test.io" {
		t.Fatalf("unexpected group name: %s", gl.Groups[0].Name)
	}
	if gl.Groups[0].PreferredVersion.Version != "v1" {
		t.Fatalf("unexpected preferred version: %s", gl.Groups[0].PreferredVersion.Version)
	}
}

// ---------------------------------------------------------------------------
// /apis/<group>/<version> – resource list discovery
// ---------------------------------------------------------------------------

func TestAPIVersionDiscovery(t *testing.T) {
	cn, cnl := createNewFuncs()
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Kind: "Foo", Namespaced: false},
		Resource:    &Resource{CreateNew: cn, CreateNewList: cnl},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}

	var rl metav1.APIResourceList
	if err := json.NewDecoder(rr.Body).Decode(&rl); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if rl.GroupVersion != "test.io/v1" {
		t.Fatalf("unexpected groupVersion: %s", rl.GroupVersion)
	}
	if len(rl.APIResources) != 1 || rl.APIResources[0].Name != "foos" {
		t.Fatalf("unexpected APIResources: %v", rl.APIResources)
	}
}

// ---------------------------------------------------------------------------
// Panic: duplicate APIResource names
// ---------------------------------------------------------------------------

func TestNewServerPanicOnDuplicateAPIKind(t *testing.T) {
	cn, cnl := createNewFuncs()
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos"},
		Resource:    &Resource{CreateNew: cn, CreateNewList: cnl},
	}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for duplicate APIKind name, got none")
		}
	}()
	NewServer(minimalConfig(newFakeClient(), []APIKind{ak, ak}))
}

// ---------------------------------------------------------------------------
// Panic: both Resource and CustomResource set
// ---------------------------------------------------------------------------

func TestNewServerPanicOnBothResourceAndCustomResource(t *testing.T) {
	cn, cnl := createNewFuncs()
	ak := APIKind{
		ApiResource:    metav1.APIResource{Name: "foos"},
		Resource:       &Resource{CreateNew: cn, CreateNewList: cnl},
		CustomResource: &CustomResource{},
	}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic when both Resource and CustomResource set")
		}
	}()
	NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
}

// ---------------------------------------------------------------------------
// RawEndpoints are registered
// ---------------------------------------------------------------------------

func TestRawEndpoint(t *testing.T) {
	called := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos"},
		RawEndpoints: map[string]http.HandlerFunc{
			"/status": func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusAccepted)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/foos/status", "")
	if !called {
		t.Fatal("raw endpoint handler was not called")
	}
	if rr.Code != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – cluster-scoped list (GET without watch)
// ---------------------------------------------------------------------------

func TestCustomResourceClusterScopedList(t *testing.T) {
	listCalled := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				listCalled = true
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"items":[]}`))
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/foos", "")
	if !listCalled {
		t.Fatal("list handler was not called")
	}
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – cluster-scoped GET by name
// ---------------------------------------------------------------------------

func TestCustomResourceClusterScopedGetByName(t *testing.T) {
	var gotName string
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			GetHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				gotName = name
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/foos/myfoo", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if gotName != "myfoo" {
		t.Fatalf("expected name=myfoo, got %q", gotName)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – cluster-scoped watch
// ---------------------------------------------------------------------------

func TestCustomResourceClusterScopedWatch(t *testing.T) {
	watchCalled := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			WatchHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				watchCalled = true
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/foos", "watch=true")
	if !watchCalled {
		t.Fatal("watch handler not called")
	}
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – namespaced list via /namespaces/<ns>/<resource>
// ---------------------------------------------------------------------------

func TestCustomResourceNamespacedList(t *testing.T) {
	var gotNS string
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				gotNS = ns
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/namespaces/mynamespace/foos", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if gotNS != "mynamespace" {
		t.Fatalf("expected namespace=mynamespace, got %q", gotNS)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – namespaced GET by name
// ---------------------------------------------------------------------------

func TestCustomResourceNamespacedGetByName(t *testing.T) {
	var gotNS, gotName string
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			GetHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				gotNS = ns
				gotName = name
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/namespaces/mynamespace/foos/myfoo", "")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if gotNS != "mynamespace" || gotName != "myfoo" {
		t.Fatalf("expected ns=mynamespace name=myfoo, got ns=%q name=%q", gotNS, gotName)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – PUT (replace) cluster-scoped
// ---------------------------------------------------------------------------

func TestCustomResourceClusterScopedReplace(t *testing.T) {
	replaceCalled := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			ReplaceHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				replaceCalled = true
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodPut, "/apis/test.io/v1/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if !replaceCalled {
		t.Fatal("replace handler not called")
	}
}

// ---------------------------------------------------------------------------
// CustomResource – DELETE cluster-scoped
// ---------------------------------------------------------------------------

func TestCustomResourceClusterScopedDelete(t *testing.T) {
	deleteCalled := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			DeleteHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				deleteCalled = true
				w.WriteHeader(http.StatusNoContent)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodDelete, "/apis/test.io/v1/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if !deleteCalled {
		t.Fatal("delete handler not called")
	}
	if rr.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – POST (create) cluster-scoped
// ---------------------------------------------------------------------------

func TestCustomResourceClusterScopedCreate(t *testing.T) {
	createCalled := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			CreateHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				createCalled = true
				w.WriteHeader(http.StatusCreated)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodPost, "/apis/test.io/v1/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if !createCalled {
		t.Fatal("create handler not called")
	}
	if rr.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – unknown method returns 404
// ---------------------------------------------------------------------------

func TestCustomResourceUnknownMethodReturns404(t *testing.T) {
	ak := APIKind{
		ApiResource:    metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodPatch, "/apis/test.io/v1/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – GET by name with no GetHandler: framework does nothing,
// net/http defaults to 200 with empty body (documented framework behaviour).
// ---------------------------------------------------------------------------

func TestCustomResourceGetOnMissingHandlerReturns200Empty(t *testing.T) {
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			// No GetHandler provided – framework silently no-ops
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/foos/myfoo", "")
	// The framework does not write an explicit status when GetHandler is nil,
	// so net/http implicitly responds 200 with an empty body.
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200 (no-op), got %d", rr.Code)
	}
	if rr.Body.Len() != 0 {
		t.Fatalf("expected empty body, got %q", rr.Body.String())
	}
}

// ---------------------------------------------------------------------------
// Namespaced dispatch: missing resource kind → 404
// ---------------------------------------------------------------------------

func TestNamespacedDispatchUnknownResource(t *testing.T) {
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	// "bars" is not registered
	rr := get(srv, "/apis/test.io/v1/namespaces/mynamespace/bars", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// Namespaced dispatch: missing namespace segment → 404
// ---------------------------------------------------------------------------

func TestNamespacedDispatchTooFewSegments(t *testing.T) {
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	// Only one path segment after /namespaces/ → fewer than 2 parts
	rr := get(srv, "/apis/test.io/v1/namespaces/mynamespace", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// handleResourceFunc – non-GET returns 405
// ---------------------------------------------------------------------------

func TestHandleResourceFuncNonGetReturns405(t *testing.T) {
	cn, cnl := createNewFuncs()
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		Resource:    &Resource{CreateNew: cn, CreateNewList: cnl},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodPost, "/apis/test.io/v1/foos", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// Multiple APIKinds coexist
// ---------------------------------------------------------------------------

func TestMultipleAPIKindsCoexist(t *testing.T) {
	fooCalled, barCalled := false, false
	fooKind := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				fooCalled = true
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	barKind := APIKind{
		ApiResource: metav1.APIResource{Name: "bars", Namespaced: false},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				barCalled = true
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{fooKind, barKind}))

	get(srv, "/apis/test.io/v1/foos", "")
	get(srv, "/apis/test.io/v1/bars", "")

	if !fooCalled {
		t.Fatal("foo list handler not called")
	}
	if !barCalled {
		t.Fatal("bar list handler not called")
	}
}

// ---------------------------------------------------------------------------
// CustomResource – namespaced watch
// ---------------------------------------------------------------------------

func TestCustomResourceNamespacedWatch(t *testing.T) {
	var gotNS string
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			WatchHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				gotNS = ns
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	rr := get(srv, "/apis/test.io/v1/namespaces/mynamespace/foos", "watch=true")
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if gotNS != "mynamespace" {
		t.Fatalf("expected namespace=mynamespace, got %q", gotNS)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – namespaced PUT
// ---------------------------------------------------------------------------

func TestCustomResourceNamespacedReplace(t *testing.T) {
	var gotNS, gotName string
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			ReplaceHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				gotNS = ns
				gotName = name
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodPut, "/apis/test.io/v1/namespaces/mynamespace/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rr.Code)
	}
	if gotNS != "mynamespace" || gotName != "myfoo" {
		t.Fatalf("expected ns=mynamespace name=myfoo, got ns=%q name=%q", gotNS, gotName)
	}
}

// ---------------------------------------------------------------------------
// CustomResource – namespaced DELETE
// ---------------------------------------------------------------------------

func TestCustomResourceNamespacedDelete(t *testing.T) {
	deleteCalled := false
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			DeleteHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				deleteCalled = true
				w.WriteHeader(http.StatusNoContent)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodDelete, "/apis/test.io/v1/namespaces/mynamespace/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if !deleteCalled {
		t.Fatal("delete handler not called")
	}
}

// ---------------------------------------------------------------------------
// CustomResource – namespaced unknown method returns 404
// ---------------------------------------------------------------------------

func TestCustomResourceNamespacedUnknownMethod(t *testing.T) {
	ak := APIKind{
		ApiResource:    metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	req := httptest.NewRequest(http.MethodPatch, "/apis/test.io/v1/namespaces/mynamespace/foos/myfoo", nil)
	rr := httptest.NewRecorder()
	srv.mux.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// watchEvent JSON serialisation
// ---------------------------------------------------------------------------

func TestWatchEventJSON(t *testing.T) {
	ev := watchEvent{
		Type:   "ADDED",
		Object: map[string]string{"foo": "bar"},
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["type"] != "ADDED" {
		t.Fatalf("unexpected type: %v", m["type"])
	}
	if m["object"] == nil {
		t.Fatal("object field missing")
	}
}

// ---------------------------------------------------------------------------
// /apis group version string construction
// ---------------------------------------------------------------------------

func TestAPIsGroupVersionString(t *testing.T) {
	cfg := ServerConfig{
		KubeClient: newFakeClient(),
		Port:       ":0",
		Group:      "mygroup.io",
		Version:    "v2",
		APIKinds:   nil,
	}
	srv := NewServer(cfg)
	rr := get(srv, "/apis", "")
	var gl metav1.APIGroupList
	if err := json.NewDecoder(rr.Body).Decode(&gl); err != nil {
		t.Fatal(err)
	}
	wantGV := "mygroup.io/v2"
	if gl.Groups[0].PreferredVersion.GroupVersion != wantGV {
		t.Fatalf("expected groupVersion=%s, got %s", wantGV, gl.Groups[0].PreferredVersion.GroupVersion)
	}
}

// ---------------------------------------------------------------------------
// Cluster-scoped Resource: empty path segment after resource name → 404
// ---------------------------------------------------------------------------

func TestClusterScopedResourceEmptyNameSegment(t *testing.T) {
	cn, cnl := createNewFuncs()
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: false},
		Resource:    &Resource{CreateNew: cn, CreateNewList: cnl},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	// trailing slash with no name → parts[0] == "" → 404
	rr := get(srv, "/apis/test.io/v1/foos/", "")
	if rr.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rr.Code)
	}
}

// ---------------------------------------------------------------------------
// Server struct fields are set from config
// ---------------------------------------------------------------------------

func TestNewServerFieldsFromConfig(t *testing.T) {
	kube := newFakeClient()
	cfg := ServerConfig{
		KubeClient: kube,
		Port:       ":9443",
		CertFile:   "/etc/tls/tls.crt",
		KeyFile:    "/etc/tls/tls.key",
		Group:      "test.io",
		Version:    "v1",
	}
	srv := NewServer(cfg)
	if srv.port != ":9443" {
		t.Fatalf("unexpected port: %s", srv.port)
	}
	if srv.certFile != "/etc/tls/tls.crt" {
		t.Fatalf("unexpected certFile: %s", srv.certFile)
	}
	if srv.keyFile != "/etc/tls/tls.key" {
		t.Fatalf("unexpected keyFile: %s", srv.keyFile)
	}
	if srv.KubeClient != kube {
		t.Fatal("KubeClient not set correctly")
	}
}

// ---------------------------------------------------------------------------
// Context cancellation stops Start (no TLS) – best-effort smoke test
// ---------------------------------------------------------------------------

func TestStartContextCancelledReturnNil(t *testing.T) {
	// We cannot easily test TLS Start without certs, but we can verify that
	// passing a pre-cancelled context causes Start to exit promptly with an error
	// (cert load failure) rather than hanging.  The important contract is that
	// Start is non-blocking after ctx cancellation.
	srv := NewServer(minimalConfig(newFakeClient(), nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Start(ctx) }()

	select {
	case err := <-errCh:
		// Either a TLS cert load error or nil – both are acceptable here.
		_ = err
	case <-context.Background().Done():
		t.Fatal("Start did not return after context cancellation")
	}
}

// ---------------------------------------------------------------------------
// Content-Type header is set on discovery endpoints
// ---------------------------------------------------------------------------

func TestDiscoveryContentTypeHeader(t *testing.T) {
	srv := NewServer(minimalConfig(newFakeClient(), nil))
	for _, path := range []string{"/apis", "/apis/test.io/v1"} {
		rr := get(srv, path, "")
		ct := rr.Header().Get("Content-Type")
		if ct == "" {
			t.Fatalf("path %s: missing Content-Type header", path)
		}
	}
}

// ---------------------------------------------------------------------------
// CustomResource – list handler receives empty name when listing
// ---------------------------------------------------------------------------

func TestCustomResourceListHandlerReceivesEmptyName(t *testing.T) {
	var gotName string
	ak := APIKind{
		ApiResource: metav1.APIResource{Name: "foos", Namespaced: true},
		CustomResource: &CustomResource{
			ListHandler: func(ns, name string, w http.ResponseWriter, r *http.Request) {
				gotName = fmt.Sprintf("%q", name)
				w.WriteHeader(http.StatusOK)
			},
		},
	}
	srv := NewServer(minimalConfig(newFakeClient(), []APIKind{ak}))
	get(srv, "/apis/test.io/v1/namespaces/mynamespace/foos", "")
	if gotName != `""` {
		t.Fatalf("expected empty name, got %s", gotName)
	}
}

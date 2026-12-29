package release

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/distribution/distribution/v3"
	"github.com/distribution/distribution/v3/manifest"
	"github.com/distribution/distribution/v3/manifest/manifestlist"
	"github.com/distribution/distribution/v3/manifest/schema2"
	"github.com/opencontainers/go-digest"
	imageapi "github.com/openshift/api/image/v1"
	"github.com/openshift/library-go/pkg/image/dockerv1client"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/genericiooptions"

	imagemanifest "github.com/openshift/oc/pkg/cli/image/manifest"
)

type recordedRequest struct {
	registry string
	method   string
	path     string
}

type requestRecorder struct {
	lock     sync.Mutex
	requests []recordedRequest
}

func (r *requestRecorder) add(registry, method, path string) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.requests = append(r.requests, recordedRequest{registry: registry, method: method, path: path})
}

func (r *requestRecorder) count(registry, path string) int {
	r.lock.Lock()
	defer r.lock.Unlock()
	count := 0
	for _, req := range r.requests {
		if req.registry == registry && req.path == path {
			count++
		}
	}
	return count
}

func (r *requestRecorder) countPrefix(registry, prefix string) int {
	r.lock.Lock()
	defer r.lock.Unlock()
	count := 0
	for _, req := range r.requests {
		if req.registry == registry && strings.HasPrefix(req.path, prefix) {
			count++
		}
	}
	return count
}

func (r *requestRecorder) total(registry string) int {
	r.lock.Lock()
	defer r.lock.Unlock()
	count := 0
	for _, req := range r.requests {
		if req.registry == registry {
			count++
		}
	}
	return count
}

func (r *requestRecorder) firstIndex(registry, path string) int {
	r.lock.Lock()
	defer r.lock.Unlock()
	for i, req := range r.requests {
		if req.registry == registry && req.path == path {
			return i
		}
	}
	return -1
}

func (r *requestRecorder) dump() string {
	r.lock.Lock()
	defer r.lock.Unlock()
	var b strings.Builder
	for _, req := range r.requests {
		fmt.Fprintf(&b, "%s %s %s\n", req.registry, req.method, req.path)
	}
	return b.String()
}

type fakeRegistryObject struct {
	body        []byte
	contentType string
}

type fakeRegistry struct {
	name     string
	server   *httptest.Server
	recorder *requestRecorder

	lock    sync.Mutex
	objects map[string]fakeRegistryObject
}

func newFakeRegistry(t *testing.T, name string, recorder *requestRecorder) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{
		name:     name,
		recorder: recorder,
		objects:  make(map[string]fakeRegistryObject),
	}
	r.server = httptest.NewServer(http.HandlerFunc(r.serveHTTP))
	t.Cleanup(r.server.Close)
	return r
}

func (r *fakeRegistry) host() string {
	return strings.TrimPrefix(r.server.URL, "http://")
}

func (r *fakeRegistry) add(repo, kind, ref string, body []byte, contentType string) {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.objects[fmt.Sprintf("/v2/%s/%s/%s", repo, kind, ref)] = fakeRegistryObject{body: body, contentType: contentType}
}

func (r *fakeRegistry) serveHTTP(w http.ResponseWriter, req *http.Request) {
	r.recorder.add(r.name, req.Method, req.URL.Path)

	if req.URL.Path == "/v2" || req.URL.Path == "/v2/" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
		return
	}

	r.lock.Lock()
	obj, ok := r.objects[req.URL.Path]
	r.lock.Unlock()
	if !ok {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[{"code":"MANIFEST_UNKNOWN","message":"manifest unknown"}]}`))
		return
	}

	w.Header().Set("Content-Type", obj.contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(obj.body)))
	if strings.Contains(req.URL.Path, "/manifests/") {
		w.Header().Set("Docker-Content-Digest", req.URL.Path[strings.LastIndex(req.URL.Path, "/")+1:])
	}
	w.WriteHeader(http.StatusOK)
	if req.Method != http.MethodHead {
		_, _ = w.Write(obj.body)
	}
}

func mustJSON(t *testing.T, value interface{}) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	return data
}

func makeTarGzLayer(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		data := files[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); err != nil {
			t.Fatalf("write tar header: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("write tar entry: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar writer: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip writer: %v", err)
	}
	return buf.Bytes()
}

func makeSchema2Manifest(t *testing.T, config []byte, layers ...[]byte) []byte {
	t.Helper()
	m := dockerv1client.DockerImageManifest{
		SchemaVersion: 2,
		MediaType:     schema2.MediaTypeManifest,
		Config: dockerv1client.Descriptor{
			MediaType: schema2.MediaTypeImageConfig,
			Digest:    digest.FromBytes(config).String(),
			Size:      int64(len(config)),
		},
	}
	for _, layer := range layers {
		m.Layers = append(m.Layers, dockerv1client.Descriptor{
			MediaType: schema2.MediaTypeLayer,
			Digest:    digest.FromBytes(layer).String(),
			Size:      int64(len(layer)),
		})
	}
	return mustJSON(t, m)
}

func makeManifestList(t *testing.T, manifests ...manifestlist.ManifestDescriptor) []byte {
	t.Helper()
	return mustJSON(t, manifestlist.ManifestList{
		Versioned: manifest.Versioned{
			SchemaVersion: 2,
			MediaType:     manifestlist.MediaTypeManifestList,
		},
		Manifests: manifests,
	})
}

func manifestDescriptor(manifestBytes []byte, architecture string) manifestlist.ManifestDescriptor {
	return manifestlist.ManifestDescriptor{
		Descriptor: distribution.Descriptor{
			MediaType: schema2.MediaTypeManifest,
			Digest:    digest.FromBytes(manifestBytes),
			Size:      int64(len(manifestBytes)),
		},
		Platform: manifestlist.PlatformSpec{OS: "linux", Architecture: architecture},
	}
}

type releaseFixtureConfig struct {
	policy            string
	releaseIndex      bool
	componentIndex    bool
	componentOnMirror bool
	componentOnSource bool
	includeReleaseMap bool
}

type releaseFixture struct {
	mirror *fakeRegistry
	source *fakeRegistry

	releaseRef          string
	releaseIndexDigest  digest.Digest
	componentRepo       string
	mirrorComponentRepo string
	componentDigest     digest.Digest
	componentManifest   digest.Digest
	componentConfig     digest.Digest
	policyPath          string
	authPath            string
}

func newReleaseFixture(t *testing.T, cfg releaseFixtureConfig) *releaseFixture {
	t.Helper()
	recorder := &requestRecorder{}
	mirror := newFakeRegistry(t, "mirror", recorder)
	source := newFakeRegistry(t, "source", recorder)

	componentRepo := "source/ocp/component"
	mirrorComponentRepo := "mirror/ocp/component"
	releaseRepo := "mirror/ocp/release"

	componentConfig := mustJSON(t, map[string]interface{}{"architecture": "amd64", "os": "linux"})
	componentLayer := makeTarGzLayer(t, map[string][]byte{"component.txt": []byte("component")})
	componentManifest := makeSchema2Manifest(t, componentConfig, componentLayer)
	componentManifestDigest := digest.FromBytes(componentManifest)

	componentDigest := componentManifestDigest
	selectedComponentManifest := componentManifestDigest
	selectedComponentConfig := digest.FromBytes(componentConfig)

	addComponent := func(registry *fakeRegistry, repo string) {
		if cfg.componentIndex {
			armConfig := mustJSON(t, map[string]interface{}{"architecture": "arm64", "os": "linux"})
			armLayer := makeTarGzLayer(t, map[string][]byte{"component.txt": []byte("arm64")})
			armManifest := makeSchema2Manifest(t, armConfig, armLayer)
			index := makeManifestList(t,
				manifestDescriptor(componentManifest, "amd64"),
				manifestDescriptor(armManifest, "arm64"),
			)
			registry.add(repo, "manifests", digest.FromBytes(index).String(), index, manifestlist.MediaTypeManifestList)
			registry.add(repo, "manifests", componentManifestDigest.String(), componentManifest, schema2.MediaTypeManifest)
			registry.add(repo, "blobs", digest.FromBytes(componentConfig).String(), componentConfig, schema2.MediaTypeImageConfig)
			registry.add(repo, "blobs", digest.FromBytes(componentLayer).String(), componentLayer, schema2.MediaTypeLayer)
			registry.add(repo, "manifests", digest.FromBytes(armManifest).String(), armManifest, schema2.MediaTypeManifest)
			registry.add(repo, "blobs", digest.FromBytes(armConfig).String(), armConfig, schema2.MediaTypeImageConfig)
			registry.add(repo, "blobs", digest.FromBytes(armLayer).String(), armLayer, schema2.MediaTypeLayer)
			return
		}
		registry.add(repo, "manifests", componentManifestDigest.String(), componentManifest, schema2.MediaTypeManifest)
		registry.add(repo, "blobs", digest.FromBytes(componentConfig).String(), componentConfig, schema2.MediaTypeImageConfig)
		registry.add(repo, "blobs", digest.FromBytes(componentLayer).String(), componentLayer, schema2.MediaTypeLayer)
	}
	if cfg.componentIndex {
		armConfig := mustJSON(t, map[string]interface{}{"architecture": "arm64", "os": "linux"})
		armLayer := makeTarGzLayer(t, map[string][]byte{"component.txt": []byte("arm64")})
		armManifest := makeSchema2Manifest(t, armConfig, armLayer)
		componentIndex := makeManifestList(t,
			manifestDescriptor(componentManifest, "amd64"),
			manifestDescriptor(armManifest, "arm64"),
		)
		componentDigest = digest.FromBytes(componentIndex)
	}
	if cfg.componentOnMirror {
		addComponent(mirror, mirrorComponentRepo)
	}
	if cfg.componentOnSource {
		addComponent(source, componentRepo)
	}

	imageReferences := imageapi.ImageStream{
		TypeMeta: metav1.TypeMeta{Kind: "ImageStream", APIVersion: "image.openshift.io/v1"},
		ObjectMeta: metav1.ObjectMeta{
			Name: "5.0.0-test",
		},
		Spec: imageapi.ImageStreamSpec{
			Tags: []imageapi.TagReference{
				{
					Name: "component-a",
					From: &corev1.ObjectReference{
						Kind: "DockerImage",
						Name: fmt.Sprintf("%s/%s@%s", source.host(), componentRepo, componentDigest),
					},
				},
			},
		},
	}
	releaseLayer := makeTarGzLayer(t, map[string][]byte{
		"release-manifests/image-references": mustJSON(t, imageReferences),
		"release-manifests/release-metadata": mustJSON(t, map[string]interface{}{"kind": "cincinnati-metadata", "version": "5.0.0-test"}),
	})
	releaseConfig := mustJSON(t, map[string]interface{}{"architecture": "amd64", "os": "linux"})
	releaseManifest := makeSchema2Manifest(t, releaseConfig, releaseLayer)
	releaseManifestDigest := digest.FromBytes(releaseManifest)
	releaseDigest := releaseManifestDigest

	if cfg.releaseIndex {
		armConfig := mustJSON(t, map[string]interface{}{"architecture": "arm64", "os": "linux"})
		armLayer := makeTarGzLayer(t, map[string][]byte{"release.txt": []byte("arm64")})
		armManifest := makeSchema2Manifest(t, armConfig, armLayer)
		releaseIndex := makeManifestList(t,
			manifestDescriptor(releaseManifest, "amd64"),
			manifestDescriptor(armManifest, "arm64"),
		)
		releaseDigest = digest.FromBytes(releaseIndex)
		mirror.add(releaseRepo, "manifests", releaseDigest.String(), releaseIndex, manifestlist.MediaTypeManifestList)
		mirror.add(releaseRepo, "manifests", digest.FromBytes(armManifest).String(), armManifest, schema2.MediaTypeManifest)
		mirror.add(releaseRepo, "blobs", digest.FromBytes(armConfig).String(), armConfig, schema2.MediaTypeImageConfig)
		mirror.add(releaseRepo, "blobs", digest.FromBytes(armLayer).String(), armLayer, schema2.MediaTypeLayer)
	}
	mirror.add(releaseRepo, "manifests", releaseManifestDigest.String(), releaseManifest, schema2.MediaTypeManifest)
	mirror.add(releaseRepo, "blobs", digest.FromBytes(releaseConfig).String(), releaseConfig, schema2.MediaTypeImageConfig)
	mirror.add(releaseRepo, "blobs", digest.FromBytes(releaseLayer).String(), releaseLayer, schema2.MediaTypeLayer)

	workDir := t.TempDir()
	authPath := filepath.Join(workDir, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"auths":{}}`), 0600); err != nil {
		t.Fatalf("write auth file: %v", err)
	}

	policyPath := filepath.Join(workDir, cfg.policy+".yaml")
	var policy string
	switch cfg.policy {
	case "idms":
		policy = fmt.Sprintf(`apiVersion: config.openshift.io/v1
kind: ImageDigestMirrorSet
metadata:
  name: test
spec:
  imageDigestMirrors:
  - source: %s/%s
    mirrors:
    - %s/%s
    mirrorSourcePolicy: NeverContactSource
`, source.host(), componentRepo, mirror.host(), mirrorComponentRepo)
		if cfg.includeReleaseMap {
			policy += fmt.Sprintf(`  - source: %s/source/ocp/release
    mirrors:
    - %s/%s
    mirrorSourcePolicy: NeverContactSource
`, source.host(), mirror.host(), releaseRepo)
		}
	case "icsp":
		policy = fmt.Sprintf(`apiVersion: operator.openshift.io/v1alpha1
kind: ImageContentSourcePolicy
metadata:
  name: test
spec:
  repositoryDigestMirrors:
  - source: %s/%s
    mirrors:
    - %s/%s
`, source.host(), componentRepo, mirror.host(), mirrorComponentRepo)
		if cfg.includeReleaseMap {
			policy += fmt.Sprintf(`  - source: %s/source/ocp/release
    mirrors:
    - %s/%s
`, source.host(), mirror.host(), releaseRepo)
		}
	default:
		t.Fatalf("unknown policy %q", cfg.policy)
	}
	if err := os.WriteFile(policyPath, []byte(policy), 0600); err != nil {
		t.Fatalf("write policy file: %v", err)
	}

	return &releaseFixture{
		mirror:              mirror,
		source:              source,
		releaseRef:          fmt.Sprintf("%s/%s@%s", mirror.host(), releaseRepo, releaseDigest),
		releaseIndexDigest:  releaseDigest,
		componentRepo:       componentRepo,
		mirrorComponentRepo: mirrorComponentRepo,
		componentDigest:     componentDigest,
		componentManifest:   selectedComponentManifest,
		componentConfig:     selectedComponentConfig,
		policyPath:          policyPath,
		authPath:            authPath,
	}
}

func (f *releaseFixture) componentManifestPath(repo string) string {
	return fmt.Sprintf("/v2/%s/manifests/%s", repo, f.componentDigest)
}

func (f *releaseFixture) selectedManifestPath(repo string) string {
	return fmt.Sprintf("/v2/%s/manifests/%s", repo, f.componentManifest)
}

func (f *releaseFixture) componentConfigPath(repo string) string {
	return fmt.Sprintf("/v2/%s/blobs/%s", repo, f.componentConfig)
}

func runLoadReleaseInfo(t *testing.T, f *releaseFixture, policy string) (*ReleaseInfo, string, error) {
	t.Helper()
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	opts := &InfoOptions{
		IOStreams: genericiooptions.IOStreams{
			In:     bytes.NewReader(nil),
			Out:    out,
			ErrOut: errOut,
		},
		FileDir:         t.TempDir(),
		SecurityOptions: imagemanifest.SecurityOptions{Insecure: true, RegistryConfig: f.authPath},
		FilterOptions:   imagemanifest.FilterOptions{FilterByOS: "linux/amd64"},
		ParallelOptions: imagemanifest.ParallelOptions{MaxPerRegistry: 4},
	}
	switch policy {
	case "idms":
		opts.IDMSFile = f.policyPath
	case "icsp":
		opts.ICSPFile = f.policyPath
	default:
		t.Fatalf("unknown policy %q", policy)
	}
	if err := opts.FilterOptions.Validate(); err != nil {
		t.Fatalf("validate filter options: %v", err)
	}
	release, err := opts.LoadReleaseInfo(f.releaseRef, true)
	return release, out.String() + errOut.String(), err
}

func TestLoadReleaseInfoComponentRetrievalUsesIDMSMirror(t *testing.T) {
	for _, testCase := range []struct {
		name             string
		config           releaseFixtureConfig
		wantErr          bool
		wantMirrorConfig bool
	}{
		{
			name: "native complete mirror",
			config: releaseFixtureConfig{
				policy:            "idms",
				componentOnMirror: true,
				componentOnSource: true,
			},
			wantMirrorConfig: true,
		},
		{
			name: "native incomplete mirror does not fall back to source",
			config: releaseFixtureConfig{
				policy:            "idms",
				componentOnMirror: false,
				componentOnSource: true,
			},
			wantErr:          true,
			wantMirrorConfig: false,
		},
		{
			name: "native source unavailable still succeeds from mirror",
			config: releaseFixtureConfig{
				policy:            "idms",
				componentOnMirror: true,
				componentOnSource: false,
			},
			wantMirrorConfig: true,
		},
		{
			name: "full index complete mirror",
			config: releaseFixtureConfig{
				policy:            "idms",
				releaseIndex:      true,
				componentIndex:    true,
				componentOnMirror: true,
				componentOnSource: true,
			},
			wantMirrorConfig: true,
		},
		{
			name: "full index incomplete mirror does not fall back to source",
			config: releaseFixtureConfig{
				policy:            "idms",
				releaseIndex:      true,
				componentIndex:    true,
				componentOnMirror: false,
				componentOnSource: true,
			},
			wantErr:          true,
			wantMirrorConfig: false,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newReleaseFixture(t, testCase.config)
			release, output, err := runLoadReleaseInfo(t, fixture, "idms")
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("expected component retrieval to fail, got success\n%s", fixture.mirror.recorder.dump())
				}
			} else {
				if err != nil {
					t.Fatalf("expected success, got error: %v\n%s", err, output)
				}
				if release == nil {
					t.Fatalf("expected release info, got nil")
				}
			}

			if got := fixture.mirror.recorder.total("source"); got != 0 {
				t.Errorf("expected zero total requests to source, got %d\n%s", got, fixture.mirror.recorder.dump())
			}
			if got := fixture.mirror.recorder.count("mirror", fixture.componentManifestPath(fixture.mirrorComponentRepo)); got == 0 {
				t.Errorf("expected mirror to receive component manifest request %s\n%s", fixture.componentManifestPath(fixture.mirrorComponentRepo), fixture.mirror.recorder.dump())
			}
			if testCase.wantMirrorConfig {
				if got := fixture.mirror.recorder.count("mirror", fixture.componentConfigPath(fixture.mirrorComponentRepo)); got == 0 {
					t.Errorf("expected mirror to receive component config request %s\n%s", fixture.componentConfigPath(fixture.mirrorComponentRepo), fixture.mirror.recorder.dump())
				}
			}

			if !testCase.wantErr && testCase.config.releaseIndex {
				if release.ManifestListDigest != fixture.releaseIndexDigest {
					t.Errorf("expected release index digest %s, got %s", fixture.releaseIndexDigest, release.ManifestListDigest)
				}
				image, ok := release.Images["component-a"]
				if !ok || image == nil {
					t.Fatalf("expected component-a image in release info")
				}
				if image.Digest != fixture.componentManifest {
					t.Errorf("expected selected component manifest %s, got %s", fixture.componentManifest, image.Digest)
				}
				if image.ListDigest != fixture.componentDigest {
					t.Errorf("expected component list digest %s, got %s", fixture.componentDigest, image.ListDigest)
				}
			}
		})
	}
}

func TestLoadReleaseInfoComponentRetrievalUsesICSPMirrorFirst(t *testing.T) {
	for _, testCase := range []struct {
		name              string
		componentOnMirror bool
		componentOnSource bool
		wantErr           bool
		wantSourceUse     bool
	}{
		{
			name:              "complete mirror",
			componentOnMirror: true,
			componentOnSource: true,
		},
		{
			name:              "missing mirror content falls back to source",
			componentOnMirror: false,
			componentOnSource: true,
			wantSourceUse:     true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newReleaseFixture(t, releaseFixtureConfig{
				policy:            "icsp",
				componentOnMirror: testCase.componentOnMirror,
				componentOnSource: testCase.componentOnSource,
			})
			_, output, err := runLoadReleaseInfo(t, fixture, "icsp")
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("expected error, got success\n%s", fixture.mirror.recorder.dump())
				}
			} else if err != nil {
				t.Fatalf("expected success, got error: %v\n%s", err, output)
			}

			mirrorManifest := fixture.componentManifestPath(fixture.mirrorComponentRepo)
			sourceManifest := fixture.componentManifestPath(fixture.componentRepo)
			if got := fixture.mirror.recorder.count("mirror", mirrorManifest); got == 0 {
				t.Errorf("expected mirror-first component request to %s\n%s", mirrorManifest, fixture.mirror.recorder.dump())
			}
			if testCase.wantSourceUse {
				if got := fixture.mirror.recorder.count("source", sourceManifest); got == 0 {
					t.Errorf("expected source fallback request to %s\n%s", sourceManifest, fixture.mirror.recorder.dump())
				}
				mirrorFirst := fixture.mirror.recorder.firstIndex("mirror", mirrorManifest)
				sourceFirst := fixture.mirror.recorder.firstIndex("source", sourceManifest)
				if mirrorFirst < 0 || sourceFirst < 0 || mirrorFirst > sourceFirst {
					t.Errorf("expected mirror to be attempted before source (mirror=%d source=%d)\n%s", mirrorFirst, sourceFirst, fixture.mirror.recorder.dump())
				}
			} else {
				if got := fixture.mirror.recorder.count("source", sourceManifest); got != 0 {
					t.Errorf("expected no source component requests, got %d\n%s", got, fixture.mirror.recorder.dump())
				}
				if got := fixture.mirror.recorder.total("source"); got != 0 {
					t.Errorf("expected zero total source requests, got %d\n%s", got, fixture.mirror.recorder.dump())
				}
				if got := fixture.mirror.recorder.count("mirror", fixture.componentConfigPath(fixture.mirrorComponentRepo)); got == 0 {
					t.Errorf("expected mirror component config request\n%s", fixture.mirror.recorder.dump())
				}
			}
		})
	}
}

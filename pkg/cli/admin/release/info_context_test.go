package release

import (
	"context"
	"fmt"
	"sync"
	"testing"

	imagereference "github.com/openshift/library-go/pkg/image/reference"

	"github.com/openshift/oc/pkg/cli/image/imagesource"
	imageinfo "github.com/openshift/oc/pkg/cli/image/info"
	imagemanifest "github.com/openshift/oc/pkg/cli/image/manifest"
)

type recordingAlternateStrategy struct {
	lock           sync.Mutex
	firstRequests  int
	failureRequest int
}

func (s *recordingAlternateStrategy) FirstRequest(ctx context.Context, locator imagereference.DockerImageReference) ([]imagereference.DockerImageReference, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.firstRequests++
	return nil, nil
}

func (s *recordingAlternateStrategy) OnFailure(ctx context.Context, locator imagereference.DockerImageReference) ([]imagereference.DockerImageReference, error) {
	s.lock.Lock()
	defer s.lock.Unlock()
	s.failureRequest++
	return nil, nil
}

func (s *recordingAlternateStrategy) counts() (int, int) {
	s.lock.Lock()
	defer s.lock.Unlock()
	return s.firstRequests, s.failureRequest
}

func TestImageRetrieverPolicyDoesNotMutateCallerContext(t *testing.T) {
	t.Run("policy is applied to a retriever-owned context", func(t *testing.T) {
		fixture := newReleaseFixture(t, releaseFixtureConfig{
			policy:            "idms",
			componentOnMirror: true,
			componentOnSource: true,
		})
		baseContext, err := (&imagemanifest.SecurityOptions{Insecure: true, RegistryConfig: fixture.authPath}).Context()
		if err != nil {
			t.Fatalf("create registry context: %v", err)
		}
		sentinel := &recordingAlternateStrategy{}
		callerContext := baseContext.WithAlternateBlobSourceStrategy(sentinel)

		ref, err := imagesource.ParseReference(fmt.Sprintf("%s/%s@%s", fixture.source.host(), fixture.componentRepo, fixture.componentDigest))
		if err != nil {
			t.Fatalf("parse source reference: %v", err)
		}
		retriever := &imageinfo.ImageRetriever{
			SecurityOptions: imagemanifest.SecurityOptions{
				Insecure:       true,
				RegistryConfig: fixture.authPath,
				CachedContext:  callerContext,
			},
			ParallelOptions: imagemanifest.ParallelOptions{MaxPerRegistry: 4},
			IDMSFile:        fixture.policyPath,
		}
		if _, err := retriever.Image(context.Background(), ref); err != nil {
			t.Fatalf("retrieve image: %v", err)
		}
		if callerContext.Alternates != sentinel {
			t.Errorf("caller context alternates were overwritten")
		}
		if first, _ := sentinel.counts(); first != 0 {
			t.Errorf("expected the caller's alternate strategy not to be used, got %d calls", first)
		}
		if got := fixture.mirror.recorder.count("mirror", fixture.selectedManifestPath(fixture.mirrorComponentRepo)); got == 0 {
			t.Errorf("expected policy to route component retrieval to mirror\n%s", fixture.mirror.recorder.dump())
		}
		if got := fixture.mirror.recorder.total("source"); got != 0 {
			t.Errorf("expected no source requests, got %d\n%s", got, fixture.mirror.recorder.dump())
		}
	})

	t.Run("empty policy preserves caller-provided alternates", func(t *testing.T) {
		fixture := newReleaseFixture(t, releaseFixtureConfig{
			policy:            "idms",
			componentOnMirror: true,
		})
		baseContext, err := (&imagemanifest.SecurityOptions{Insecure: true, RegistryConfig: fixture.authPath}).Context()
		if err != nil {
			t.Fatalf("create registry context: %v", err)
		}
		sentinel := &recordingAlternateStrategy{}
		callerContext := baseContext.WithAlternateBlobSourceStrategy(sentinel)

		ref, err := imagesource.ParseReference(fixture.releaseRef)
		if err != nil {
			t.Fatalf("parse release reference: %v", err)
		}
		retriever := &imageinfo.ImageRetriever{
			SecurityOptions: imagemanifest.SecurityOptions{
				Insecure:       true,
				RegistryConfig: fixture.authPath,
				CachedContext:  callerContext,
			},
			ParallelOptions: imagemanifest.ParallelOptions{MaxPerRegistry: 4},
		}
		if _, err := retriever.Image(context.Background(), ref); err != nil {
			t.Fatalf("retrieve image: %v", err)
		}
		if callerContext.Alternates != sentinel {
			t.Errorf("caller context alternates were overwritten")
		}
		if first, _ := sentinel.counts(); first == 0 {
			t.Errorf("expected caller-provided alternate strategy to be used")
		}
	})
}

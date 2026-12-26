package nodeimage

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	ocpv1 "github.com/openshift/api/config/v1"
	operatorv1alpha1 "github.com/openshift/api/operator/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift/library-go/pkg/image/reference"
	"github.com/openshift/oc/pkg/cli/image/strategy"
)

var defaultIdmsSetList = ocpv1.ImageDigestMirrorSetList{
	TypeMeta: metav1.TypeMeta{},
	ListMeta: metav1.ListMeta{
		ResourceVersion: "15",
	},
	Items: []ocpv1.ImageDigestMirrorSet{
		{
			TypeMeta:   metav1.TypeMeta{},
			ObjectMeta: metav1.ObjectMeta{Name: "image-digest-mirror", Namespace: "test"},
			Spec: ocpv1.ImageDigestMirrorSetSpec{
				ImageDigestMirrors: []ocpv1.ImageDigestMirrors{
					{
						Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						Mirrors: []ocpv1.ImageMirror{
							"virthost.test:5000/localimages/local-release-image",
						},
					},
					{
						Source: "registry.ci.openshift.org/ocp/release",
						Mirrors: []ocpv1.ImageMirror{
							"virthost.test:5000/localimages/local-dev",
						},
					},
				},
			},
		},
	},
}

var defaultIdms = `apiVersion: config.openshift.io/v1
kind: ImageDigestMirrorSet
metadata:
  name: image-digest
spec:
  imageDigestMirrors:
  - mirrors:
    - virthost.test:5000/localimages/local-release-image
    source: quay.io/openshift-release-dev/ocp-v4.0-art-dev
  - mirrors:
    - virthost.test:5000/localimages/local-dev
    source: registry.ci.openshift.org/ocp/release
status: {}
`

var defaultIcspList = operatorv1alpha1.ImageContentSourcePolicyList{
	TypeMeta: metav1.TypeMeta{},
	ListMeta: metav1.ListMeta{
		ResourceVersion: "15",
	},
	Items: []operatorv1alpha1.ImageContentSourcePolicy{
		{
			TypeMeta:   metav1.TypeMeta{},
			ObjectMeta: metav1.ObjectMeta{Name: "image-policy", Namespace: "test"},
			Spec: operatorv1alpha1.ImageContentSourcePolicySpec{
				RepositoryDigestMirrors: []operatorv1alpha1.RepositoryDigestMirrors{
					{
						Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						Mirrors: []string{
							"virthost.test:5000/localimages/local-release-image",
						},
					},
					{
						Source: "registry.ci.openshift.org/ocp/release",
						Mirrors: []string{
							"virthost.test:5000/localimages/local-dev",
						},
					},
				},
			},
		},
	},
}

var icspListDifferentThanIdms = operatorv1alpha1.ImageContentSourcePolicyList{
	TypeMeta: metav1.TypeMeta{},
	ListMeta: metav1.ListMeta{
		ResourceVersion: "15",
	},
	Items: []operatorv1alpha1.ImageContentSourcePolicy{
		{
			TypeMeta:   metav1.TypeMeta{},
			ObjectMeta: metav1.ObjectMeta{Name: "image-policy", Namespace: "test"},
			Spec: operatorv1alpha1.ImageContentSourcePolicySpec{
				RepositoryDigestMirrors: []operatorv1alpha1.RepositoryDigestMirrors{
					{
						Source: "example.com/ocp-v4.0-art-dev",
						Mirrors: []string{
							"localimages/local-release-image",
						},
					},
					{
						Source: "example.com/ocp/release",
						Mirrors: []string{
							"localimages/local-dev",
						},
					},
				},
			},
		},
	},
}

// Wildcard source fixtures. The IDMS API permits the "*." wildcard form but
// not "**."; the ticket names both spellings, and ICSP has no equivalent
// kubebuilder pattern. The direct IDMS fixtures intentionally bypass API
// validation so both forms are covered at the node-image boundary.
var idmsWithWildcard = ocpv1.ImageDigestMirrorSetList{
	Items: []ocpv1.ImageDigestMirrorSet{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "wildcard-idms"},
			Spec: ocpv1.ImageDigestMirrorSetSpec{
				ImageDigestMirrors: []ocpv1.ImageDigestMirrors{
					{
						Source: "*.redhat.com",
						Mirrors: []ocpv1.ImageMirror{
							"mirror.internal/redhat",
						},
					},
					{
						Source: "**.redhat.com",
						Mirrors: []ocpv1.ImageMirror{
							"mirror.internal/double-wildcard",
						},
					},
					{
						Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						Mirrors: []ocpv1.ImageMirror{
							"virthost.test:5000/localimages/local-release-image",
						},
					},
				},
			},
		},
	},
}

var icspWithWildcard = operatorv1alpha1.ImageContentSourcePolicyList{
	Items: []operatorv1alpha1.ImageContentSourcePolicy{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "wildcard-icsp"},
			Spec: operatorv1alpha1.ImageContentSourcePolicySpec{
				RepositoryDigestMirrors: []operatorv1alpha1.RepositoryDigestMirrors{
					{
						Source: "*.redhat.com",
						Mirrors: []string{
							"mirror.internal/redhat",
						},
					},
					{
						Source: "**.redhat.com",
						Mirrors: []string{
							"mirror.internal/double-wildcard",
						},
					},
					{
						Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						Mirrors: []string{
							"virthost.test:5000/localimages/local-release-image",
						},
					},
				},
			},
		},
	},
}

var idmsAllWildcard = ocpv1.ImageDigestMirrorSetList{
	Items: []ocpv1.ImageDigestMirrorSet{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "all-wildcard-idms"},
			Spec: ocpv1.ImageDigestMirrorSetSpec{
				ImageDigestMirrors: []ocpv1.ImageDigestMirrors{
					{
						Source: "*.redhat.com",
						Mirrors: []ocpv1.ImageMirror{
							"mirror.internal/redhat",
						},
					},
					{
						Source: "**.redhat.io",
						Mirrors: []ocpv1.ImageMirror{
							"mirror.internal/double-wildcard-io",
						},
					},
				},
			},
		},
	},
}

var icspAllWildcard = operatorv1alpha1.ImageContentSourcePolicyList{
	Items: []operatorv1alpha1.ImageContentSourcePolicy{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "all-wildcard-icsp"},
			Spec: operatorv1alpha1.ImageContentSourcePolicySpec{
				RepositoryDigestMirrors: []operatorv1alpha1.RepositoryDigestMirrors{
					{
						Source: "*.redhat.com",
						Mirrors: []string{
							"mirror.internal/redhat",
						},
					},
					{
						Source: "**.redhat.io",
						Mirrors: []string{
							"mirror.internal/double-wildcard-io",
						},
					},
				},
			},
		},
	},
}

var idmsAllWildcardPlusValid = ocpv1.ImageDigestMirrorSetList{
	Items: []ocpv1.ImageDigestMirrorSet{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "all-wildcard-idms"},
			Spec: ocpv1.ImageDigestMirrorSetSpec{
				ImageDigestMirrors: []ocpv1.ImageDigestMirrors{
					{
						Source: "*.redhat.com",
						Mirrors: []ocpv1.ImageMirror{
							"mirror.internal/redhat",
						},
					},
				},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "valid-idms"},
			Spec: ocpv1.ImageDigestMirrorSetSpec{
				ImageDigestMirrors: []ocpv1.ImageDigestMirrors{
					{
						Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
						Mirrors: []ocpv1.ImageMirror{
							"virthost.test:5000/localimages/local-release-image",
						},
					},
				},
			},
		},
	},
}

var idmsWithWildcardExpected = `apiVersion: config.openshift.io/v1
kind: ImageDigestMirrorSet
metadata:
  name: image-digest
spec:
  imageDigestMirrors:
  - mirrors:
    - virthost.test:5000/localimages/local-release-image
    source: quay.io/openshift-release-dev/ocp-v4.0-art-dev
status: {}
`

var icspPlusIdms = `apiVersion: config.openshift.io/v1
kind: ImageDigestMirrorSet
metadata:
  name: image-digest
spec:
  imageDigestMirrors:
  - mirrors:
    - virthost.test:5000/localimages/local-release-image
    source: quay.io/openshift-release-dev/ocp-v4.0-art-dev
  - mirrors:
    - virthost.test:5000/localimages/local-dev
    source: registry.ci.openshift.org/ocp/release
  - mirrors:
    - localimages/local-release-image
    source: example.com/ocp-v4.0-art-dev
  - mirrors:
    - localimages/local-dev
    source: example.com/ocp/release
status: {}
`

func TestGetIdmsContents(t *testing.T) {
	testCases := []struct {
		name          string
		idmsSetList   *ocpv1.ImageDigestMirrorSetList
		icspSetList   *operatorv1alpha1.ImageContentSourcePolicyList
		expectedIdms  []byte
		expectedError string
	}{
		{
			name:         "IDMS Only mirrors",
			idmsSetList:  &defaultIdmsSetList,
			icspSetList:  nil,
			expectedIdms: []byte(defaultIdms),
		},
		{
			name:         "ICSP Only mirrors",
			idmsSetList:  nil,
			icspSetList:  &defaultIcspList,
			expectedIdms: []byte(defaultIdms),
		},
		{
			name:         "IDMS and ICSP mirrors the same",
			idmsSetList:  &defaultIdmsSetList,
			icspSetList:  &defaultIcspList,
			expectedIdms: []byte(defaultIdms),
		},
		{
			name:         "IDMS and ICSP mirrors are different",
			idmsSetList:  &defaultIdmsSetList,
			icspSetList:  &icspListDifferentThanIdms,
			expectedIdms: []byte(icspPlusIdms),
		},
		{
			name:         "IDMS wildcard sources are skipped",
			idmsSetList:  &idmsWithWildcard,
			icspSetList:  nil,
			expectedIdms: []byte(idmsWithWildcardExpected),
		},
		{
			name:          "IDMS all wildcard sources returns error",
			idmsSetList:   &idmsAllWildcard,
			icspSetList:   nil,
			expectedError: "all mirror sources were wildcard entries",
		},
		{
			name:         "ICSP wildcard sources are skipped",
			idmsSetList:  nil,
			icspSetList:  &icspWithWildcard,
			expectedIdms: []byte(idmsWithWildcardExpected),
		},
		{
			name:          "ICSP all wildcard sources returns error",
			idmsSetList:   nil,
			icspSetList:   &icspAllWildcard,
			expectedError: "all mirror sources were wildcard entries",
		},
		{
			name:         "all-wildcard IDMS with another valid IDMS succeeds",
			idmsSetList:  &idmsAllWildcardPlusValid,
			icspSetList:  nil,
			expectedIdms: []byte(idmsWithWildcardExpected),
		},
		{
			name:         "all-wildcard IDMS with valid ICSP succeeds",
			idmsSetList:  &idmsAllWildcard,
			icspSetList:  &defaultIcspList,
			expectedIdms: []byte(defaultIdms),
		},
		{
			name:         "valid IDMS with all-wildcard ICSP succeeds",
			idmsSetList:  &defaultIdmsSetList,
			icspSetList:  &icspAllWildcard,
			expectedIdms: []byte(defaultIdms),
		},
		{
			name:          "all-wildcard IDMS and ICSP returns error",
			idmsSetList:   &idmsAllWildcard,
			icspSetList:   &icspAllWildcard,
			expectedError: "all mirror sources were wildcard entries",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			idmsContents, err := getIdmsContents(nil, tc.idmsSetList, tc.icspSetList)

			if tc.expectedError == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if !reflect.DeepEqual(tc.expectedIdms, idmsContents) {
					t.Errorf("Expected:\n%s\ngot:\n%s", tc.expectedIdms, idmsContents)
				}
			} else {
				if err == nil {
					t.Fatalf("expected error not received: %s", tc.expectedError)
				}
				if !strings.Contains(err.Error(), tc.expectedError) {
					t.Errorf("expected error containing %q, got: %v", tc.expectedError, err)
				}
			}
		})
	}
}

func TestGetIdmsContentsWarnings(t *testing.T) {
	testCases := []struct {
		name             string
		idmsSetList      *ocpv1.ImageDigestMirrorSetList
		icspSetList      *operatorv1alpha1.ImageContentSourcePolicyList
		wantWarnings     []string
		wantWarningCount int
	}{
		{
			name:        "IDMS wildcard warning includes resource name counts and disconnected caveat",
			idmsSetList: &idmsWithWildcard,
			wantWarnings: []string{
				`Warning: skipped 2 wildcard source(s) from ImageDigestMirrorSet "wildcard-idms"`,
				`The remaining 1 mirror(s) may not be sufficient for disconnected operations`,
			},
			wantWarningCount: 1,
		},
		{
			name:        "ICSP wildcard warning includes resource name counts and disconnected caveat",
			icspSetList: &icspWithWildcard,
			wantWarnings: []string{
				`Warning: skipped 2 wildcard source(s) from ImageContentSourcePolicy "wildcard-icsp"`,
				`The remaining 1 mirror(s) may not be sufficient for disconnected operations`,
			},
			wantWarningCount: 1,
		},
		{
			name:             "non-wildcard sources do not warn",
			idmsSetList:      &defaultIdmsSetList,
			icspSetList:      &defaultIcspList,
			wantWarningCount: 0,
		},
		{
			name:             "empty resources do not warn",
			idmsSetList:      &ocpv1.ImageDigestMirrorSetList{},
			icspSetList:      &operatorv1alpha1.ImageContentSourcePolicyList{},
			wantWarningCount: 0,
		},
		{
			name:        "all-wildcard IDMS warns when valid ICSP supplies mirrors",
			idmsSetList: &idmsAllWildcard,
			icspSetList: &defaultIcspList,
			wantWarnings: []string{
				`Warning: skipped 2 wildcard source(s) from ImageDigestMirrorSet "all-wildcard-idms"`,
				`The remaining 0 mirror(s) may not be sufficient for disconnected operations`,
			},
			wantWarningCount: 1,
		},
		{
			name:        "IDMS and ICSP each warn for their own resources",
			idmsSetList: &idmsWithWildcard,
			icspSetList: &icspWithWildcard,
			wantWarnings: []string{
				`ImageDigestMirrorSet "wildcard-idms"`,
				`ImageContentSourcePolicy "wildcard-icsp"`,
			},
			wantWarningCount: 2,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			if _, err := getIdmsContents(&output, tc.idmsSetList, tc.icspSetList); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := strings.Count(output.String(), "Warning:"); got != tc.wantWarningCount {
				t.Errorf("expected %d warning(s), got %d:\n%s", tc.wantWarningCount, got, output.String())
			}
			for _, want := range tc.wantWarnings {
				if !strings.Contains(output.String(), want) {
					t.Errorf("expected output to contain %q, got:\n%s", want, output.String())
				}
			}
		})
	}
}

func firstRequestForIDMSContents(t *testing.T, contents []byte, image string) ([]string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "idms.yaml")
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatalf("failed to write generated IDMS: %v", err)
	}
	imageRef, err := reference.Parse(image)
	if err != nil {
		t.Fatalf("failed to parse target image: %v", err)
	}
	alternates, err := strategy.NewIDMSExplicitStrategy(path).FirstRequest(context.Background(), imageRef)
	if err != nil {
		return nil, err
	}
	var got []string
	for _, alt := range alternates {
		got = append(got, alt.Exact())
	}
	return got, nil
}

func TestGetIdmsContentsWildcardSourcesAcceptedByExplicitStrategy(t *testing.T) {
	testCases := []struct {
		name        string
		idmsSetList *ocpv1.ImageDigestMirrorSetList
		icspSetList *operatorv1alpha1.ImageContentSourcePolicyList
	}{
		{
			name:        "IDMS wildcard sources",
			idmsSetList: &idmsWithWildcard,
		},
		{
			name:        "ICSP wildcard sources",
			icspSetList: &icspWithWildcard,
		},
		{
			name:        "all-wildcard IDMS with valid ICSP",
			idmsSetList: &idmsAllWildcard,
			icspSetList: &defaultIcspList,
		},
		{
			name:        "valid IDMS with all-wildcard ICSP",
			idmsSetList: &defaultIdmsSetList,
			icspSetList: &icspAllWildcard,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			contents, err := getIdmsContents(nil, tc.idmsSetList, tc.icspSetList)
			if err != nil {
				t.Fatalf("getIdmsContents returned unexpected error: %v", err)
			}
			if strings.Contains(string(contents), "*") {
				t.Errorf("wildcard source leaked into generated IDMS:\n%s", contents)
			}
			got, err := firstRequestForIDMSContents(t, contents, "quay.io/openshift-release-dev/ocp-v4.0-art-dev:4.5")
			if err != nil {
				t.Fatalf("generated IDMS was rejected by the production explicit strategy: %v", err)
			}
			want := []string{
				"virthost.test:5000/localimages/local-release-image",
				"quay.io/openshift-release-dev/ocp-v4.0-art-dev",
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("alternates = %v, want %v", got, want)
			}
		})
	}
}

func TestNonWildcardMalformedSourceReachesExplicitStrategy(t *testing.T) {
	const malformedSource = ".invalid-source-spec"
	testCases := []struct {
		name        string
		idmsSetList *ocpv1.ImageDigestMirrorSetList
		icspSetList *operatorv1alpha1.ImageContentSourcePolicyList
	}{
		{
			name: "IDMS",
			idmsSetList: &ocpv1.ImageDigestMirrorSetList{Items: []ocpv1.ImageDigestMirrorSet{{
				ObjectMeta: metav1.ObjectMeta{Name: "malformed-idms"},
				Spec: ocpv1.ImageDigestMirrorSetSpec{
					ImageDigestMirrors: []ocpv1.ImageDigestMirrors{{
						Source:  malformedSource,
						Mirrors: []ocpv1.ImageMirror{"virthost.test:5000/local/release"},
					}},
				},
			}}},
		},
		{
			name: "ICSP",
			icspSetList: &operatorv1alpha1.ImageContentSourcePolicyList{Items: []operatorv1alpha1.ImageContentSourcePolicy{{
				ObjectMeta: metav1.ObjectMeta{Name: "malformed-icsp"},
				Spec: operatorv1alpha1.ImageContentSourcePolicySpec{
					RepositoryDigestMirrors: []operatorv1alpha1.RepositoryDigestMirrors{{
						Source:  malformedSource,
						Mirrors: []string{"virthost.test:5000/local/release"},
					}},
				},
			}}},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			contents, err := getIdmsContents(&output, tc.idmsSetList, tc.icspSetList)
			if err != nil {
				t.Fatalf("getIdmsContents returned unexpected error: %v", err)
			}
			if !strings.Contains(string(contents), malformedSource) {
				t.Fatalf("malformed non-wildcard source was unexpectedly filtered:\n%s", contents)
			}
			if strings.Contains(output.String(), "Warning:") {
				t.Fatalf("malformed non-wildcard source must not be treated as a wildcard:\n%s", output.String())
			}
			_, err = firstRequestForIDMSContents(t, contents, "quay.io/ocp-test/release:4.5")
			if err == nil || !strings.Contains(err.Error(), `invalid source ".invalid-source-spec"`) {
				t.Fatalf("expected the strategy to reject the malformed source, got: %v", err)
			}
		})
	}
}

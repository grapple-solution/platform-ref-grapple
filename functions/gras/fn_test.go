package main

import (
	"context"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/crossplane/crossplane-runtime/pkg/logging"
	fnv1beta1 "github.com/crossplane/function-sdk-go/proto/v1beta1"
	"github.com/crossplane/function-sdk-go/resource"
)

const input = `{
	"apiVersion": "template.fn.crossplane.io/v1beta1",
	"kind": "Input",
	"asnameNamingScheme": "{{ .parent }}",
	"mapiNamingScheme": "{{ .asname }}-grapi-mapi"
}`

func run(t *testing.T, xr string) *fnv1beta1.RunFunctionResponse {
	t.Helper()
	f := &Function{log: logging.NewNopLogger()}
	rsp, err := f.RunFunction(context.Background(), &fnv1beta1.RunFunctionRequest{
		Input: resource.MustStructJSON(input),
		Observed: &fnv1beta1.State{
			Composite: &fnv1beta1.Resource{Resource: resource.MustStructJSON(xr)},
		},
	})
	if err != nil {
		t.Fatalf("RunFunction: %v", err)
	}
	return rsp
}

func TestRunFunction(t *testing.T) {
	child := func(kind, name string, spec map[string]any) map[string]any {
		return map[string]any{
			"apiVersion": "grsf.grpl.io/v1alpha1",
			"kind":       kind,
			"metadata":   map[string]any{"name": name},
			"spec":       spec,
		}
	}
	claimRef := func(kind, name string) map[string]any {
		return map[string]any{"apiVersion": "grsf.grpl.io/v1alpha1", "kind": kind, "namespace": "ns", "name": name}
	}
	secretRef := func(name string) map[string]any {
		return map[string]any{"namespace": "ns", "name": name}
	}

	cases := map[string]struct {
		reason string
		xr     string
		want   map[string]any
	}{
		"ClaimKeepsNames": {
			reason: "Children of a claim are named after the claim, not after the composite with its random suffix",
			xr: `{
				"metadata": {"name": "ns-app-nnwl7"},
				"spec": {
					"claimRef": {"name": "ns-app", "namespace": "ns"},
					"ssl": true,
					"grapis": [{"name": "ns-app", "spec": {"name": "custom", "ssl": false}}],
					"gruims": [{"name": "ui", "spec": {}}]
				}
			}`,
			want: map[string]any{
				"grapi-0": child("CompositeGrappleApi", "ns-app", map[string]any{
					"asname": "ns-app", "name": "custom", "ssl": false,
					"claimRef": claimRef("GrappleApi", "ns-app"),
				}),
				"gruim-0": child("CompositeGrappleUiModule", "ns-app-ui", map[string]any{
					"asname": "ns-app", "mapi": "ns-app-grapi-mapi", "ssl": true,
					"claimRef": claimRef("GrappleUiModule", "ns-app-ui"),
				}),
			},
		},
		"ClaimWinsOverSpec": {
			reason: "A claim that also sets name and connection secret keeps its names",
			xr: `{
				"metadata": {"name": "ns-app-nnwl7"},
				"spec": {
					"name": "other",
					"writeConnectionSecretToRef": {"name": "s", "namespace": "elsewhere"},
					"claimRef": {"name": "ns-app", "namespace": "ns"},
					"grapis": [{"name": "ns-app"}]
				}
			}`,
			want: map[string]any{
				"grapi-0": child("CompositeGrappleApi", "ns-app", map[string]any{
					"asname": "ns-app", "claimRef": claimRef("GrappleApi", "ns-app"),
				}),
			},
		},
		"DirectComposite": {
			reason: "A direct composite uses its own name and the namespace of its connection secret",
			xr: `{
				"metadata": {"name": "ns-app"},
				"spec": {
					"writeConnectionSecretToRef": {"name": "s", "namespace": "ns"},
					"grapis": [{"name": "ns-app"}],
					"gruims": [{"name": "ns-app"}]
				}
			}`,
			want: map[string]any{
				"grapi-0": child("CompositeGrappleApi", "ns-app", map[string]any{
					"asname": "ns-app", "name": "ns-app",
					"writeConnectionSecretToRef": secretRef("ns-app-grapi-composite-secret"),
				}),
				"gruim-0": child("CompositeGrappleUiModule", "ns-app", map[string]any{
					"asname": "ns-app", "name": "ns-app", "mapi": "ns-app-grapi-mapi",
					"writeConnectionSecretToRef": secretRef("ns-app-gruim-composite-secret"),
				}),
			},
		},
		"DirectCompositeWithName": {
			reason: "spec.name overrides the name of a direct composite",
			xr: `{
				"metadata": {"name": "ns-app"},
				"spec": {
					"name": "short",
					"writeConnectionSecretToRef": {"name": "s", "namespace": "ns"},
					"grapis": [{"name": "api"}]
				}
			}`,
			want: map[string]any{
				"grapi-0": child("CompositeGrappleApi", "short-api", map[string]any{
					"asname": "short", "name": "short-api",
					"writeConnectionSecretToRef": secretRef("short-api-grapi-composite-secret"),
				}),
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rsp := run(t, tc.xr)
			if len(rsp.GetResults()) != 0 {
				t.Fatalf("unexpected results: %v", rsp.GetResults())
			}
			got := map[string]any{}
			for k, r := range rsp.GetDesired().GetResources() {
				got[k] = r.GetResource().AsMap()
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("%s\n-want, +got:\n%s", tc.reason, diff)
			}
		})
	}
}

func TestRunFunctionWithoutNamespace(t *testing.T) {
	for name, xr := range map[string]string{
		"NoSecretRef":            `{"metadata": {"name": "app"}, "spec": {"grapis": [{"name": "app"}]}}`,
		"SecretRefWithoutTarget": `{"metadata": {"name": "app"}, "spec": {"writeConnectionSecretToRef": {"name": "s"}, "grapis": [{"name": "app"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			rsp := run(t, xr)
			if len(rsp.GetResults()) != 1 || rsp.GetResults()[0].GetSeverity() != fnv1beta1.Severity_SEVERITY_FATAL {
				t.Errorf("want one fatal result, got %v", rsp.GetResults())
			}
			if n := len(rsp.GetDesired().GetResources()); n != 0 {
				t.Errorf("want no resources, got %d", n)
			}
		})
	}
}

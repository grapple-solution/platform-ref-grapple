package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"text/template"

	"github.com/crossplane/crossplane-runtime/pkg/errors"
	"github.com/crossplane/crossplane-runtime/pkg/logging"
	fnv1beta1 "github.com/crossplane/function-sdk-go/proto/v1beta1"
	"github.com/crossplane/function-sdk-go/request"
	"github.com/crossplane/function-sdk-go/resource"
	"github.com/crossplane/function-sdk-go/resource/composed"
	"github.com/crossplane/function-sdk-go/response"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/crossplane/function-example/input/v1beta1"
)

// Function returns whatever response you ask it to.
type Function struct {
	fnv1beta1.UnimplementedFunctionRunnerServiceServer
	log logging.Logger
}

// RunFunction runs the Function.
func (f *Function) RunFunction(_ context.Context, req *fnv1beta1.RunFunctionRequest) (*fnv1beta1.RunFunctionResponse, error) {
	f.log.Info("Running GRAS logic function", "tag", req.GetMeta().GetTag())

	rsp := response.To(req, response.DefaultTTL)

	// Get the input to the function
	in := &v1beta1.Input{}
	if err := request.GetInput(req, in); err != nil {
		response.Fatal(rsp, errors.Wrapf(err, "cannot get function input"))
		return rsp, nil
	}

	// Get the observed composite resource (XR)
	xr, err := request.GetObservedCompositeResource(req)
	if err != nil {
		response.Fatal(rsp, errors.Wrapf(err, "cannot get observed composite resource"))
		return rsp, nil
	}

	// Extract spec from XR
	spec, ok := xr.Resource.Object["spec"].(map[string]interface{})
	if !ok {
		f.log.Info("XR has no spec, skipping")
		return rsp, nil
	}

	// Define defaults from GRAS spec
	parent := getParent(xr.Resource.GetName(), spec)
	if parent.namespace == "" {
		response.Fatal(rsp, errors.New("cannot determine the target namespace: set spec.writeConnectionSecretToRef.namespace"))
		return rsp, nil
	}

	// Use configurable asname pattern if missing from spec
	asname, _ := spec["asname"].(string)
	if asname == "" && in.AsnameNamingScheme != "" {
		res, err := f.renderTemplate(in.AsnameNamingScheme, map[string]string{
			"parent": parent.name,
		})
		if err == nil {
			asname = res
		}
	}
	// Fallback to the parent name if no scheme is provided (as a safety measure)
	// if asname == "" {
	// 	asname = parent.name
	// }

	grasDefaults := map[string]interface{}{
		"asname":        asname,
		"grasversion":   spec["grasversion"],
		"clusterdomain": spec["clusterdomain"],
		"customheader":  spec["customheader"],
		"dev":           spec["dev"],
		"ingress":       spec["ingress"],
		"ssl":           spec["ssl"],
		"sslissuer":     spec["sslissuer"],
		"autoscaling":   spec["autoscaling"],
		"resources":     spec["resources"],
	}

	// Get existing desired resources to avoid overwriting others (like the license check step)
	desired, err := request.GetDesiredComposedResources(req)
	if err != nil {
		response.Fatal(rsp, errors.Wrapf(err, "cannot get desired composed resources"))
		return rsp, nil
	}

	// Process Grapis
	// Map to store grapi names for gruim mapping
	grapiMap := make(map[string]string)

	if grapis, ok := spec["grapis"].([]interface{}); ok {
		for i, g := range grapis {
			grapi, ok := g.(map[string]interface{})
			if !ok {
				continue
			}

			name, _ := grapi["name"].(string)
			grapiSpec, _ := grapi["spec"].(map[string]interface{})
			if grapiSpec == nil {
				grapiSpec = make(map[string]interface{})
			}

			// Apply defaults
			applyDefaults(grapiSpec, grasDefaults)

			childName := parent.childName(name)
			grapiMap[name] = childName // Store for gruims

			parent.setChildIdentity(grapiSpec, "GrappleApi", childName, "grapi")

			// Create CompositeGrappleApi resource
			res := &composed.Unstructured{
				Unstructured: unstructured.Unstructured{
					Object: map[string]interface{}{
						"apiVersion": "grsf.grpl.io/v1alpha1",
						"kind":       "CompositeGrappleApi",
						"metadata": map[string]interface{}{
							"name": childName,
						},
						"spec": grapiSpec,
					},
				},
			}

			resourceName := fmt.Sprintf("grapi-%d", i)
			desired[resource.Name(resourceName)] = &resource.DesiredComposed{
				Resource: res,
			}
		}
	}

	// Process Gruims
	if gruims, ok := spec["gruims"].([]interface{}); ok {
		for i, g := range gruims {
			gruim, ok := g.(map[string]interface{})
			if !ok {
				continue
			}

			name, _ := gruim["name"].(string)
			gruimSpec, _ := gruim["spec"].(map[string]interface{})
			if gruimSpec == nil {
				gruimSpec = make(map[string]interface{})
			}

			// Apply defaults
			applyDefaults(gruimSpec, grasDefaults)

			childName := parent.childName(name)

			// Use configurable mapi pattern if provided
			// mapi := fmt.Sprintf("%s-grapi-mapi", asname)
			mapi := ""
			if in.MapiNamingScheme != "" {
				res, err := f.renderTemplate(in.MapiNamingScheme, map[string]string{
					"asname": asname,
				})
				if err == nil {
					mapi = res
				}
			}
			gruimSpec["mapi"] = mapi
			parent.setChildIdentity(gruimSpec, "GrappleUiModule", childName, "gruim")

			// Create CompositeGrappleUiModule resource
			res := &composed.Unstructured{
				Unstructured: unstructured.Unstructured{
					Object: map[string]interface{}{
						"apiVersion": "grsf.grpl.io/v1alpha1",
						"kind":       "CompositeGrappleUiModule",
						"metadata": map[string]interface{}{
							"name": childName,
						},
						"spec": gruimSpec,
					},
				},
			}

			resourceName := fmt.Sprintf("gruim-%d", i)
			desired[resource.Name(resourceName)] = &resource.DesiredComposed{
				Resource: res,
			}
		}
	}

	// Set desired resources in response
	if err := response.SetDesiredComposedResources(rsp, desired); err != nil {
		response.Fatal(rsp, errors.Wrapf(err, "cannot set desired composed resources"))
		return rsp, nil
	}

	return rsp, nil
}

// parentRef identifies the application set the children belong to.
type parentRef struct {
	name      string
	namespace string
	// claimed is true when the application set was created through a claim.
	claimed bool
}

// getParent resolves name and namespace of the application set. The claim comes
// first: the composite of a claim has a random suffix, and using that name would
// rename the children of every application that already exists.
func getParent(xrName string, spec map[string]interface{}) parentRef {
	if claimRef, ok := spec["claimRef"].(map[string]interface{}); ok {
		name, _ := claimRef["name"].(string)
		namespace, _ := claimRef["namespace"].(string)
		if name != "" {
			return parentRef{name: name, namespace: namespace, claimed: true}
		}
	}

	p := parentRef{name: xrName}
	if name, _ := spec["name"].(string); name != "" {
		p.name = name
	}
	if ref, ok := spec["writeConnectionSecretToRef"].(map[string]interface{}); ok {
		p.namespace, _ = ref["namespace"].(string)
	}
	return p
}

// childName prefixes the name with the parent name, unless it already has it.
func (p parentRef) childName(name string) string {
	if name == p.name || strings.HasPrefix(name, p.name+"-") {
		return name
	}
	return fmt.Sprintf("%s-%s", p.name, name)
}

// setChildIdentity tells the child composition which name and namespace to use.
// Children of a claim keep getting a claimRef, exactly as before, so they work with
// old and new composition revisions. The secret of the child composite must differ
// from "<name>-<suffix>-secret", which belongs to the Helm release.
func (p parentRef) setChildIdentity(childSpec map[string]interface{}, claimKind, childName, suffix string) {
	if p.claimed {
		childSpec["claimRef"] = map[string]interface{}{
			"apiVersion": "grsf.grpl.io/v1alpha1",
			"kind":       claimKind,
			"namespace":  p.namespace,
			"name":       childName,
		}
		return
	}
	childSpec["name"] = childName
	childSpec["writeConnectionSecretToRef"] = map[string]interface{}{
		"namespace": p.namespace,
		"name":      fmt.Sprintf("%s-%s-composite-secret", childName, suffix),
	}
}

func applyDefaults(childSpec map[string]interface{}, defaults map[string]interface{}) {
	for k, v := range defaults {
		if v == nil {
			continue
		}
		// If field is missing or null in child, use default from parent
		if val, exists := childSpec[k]; !exists || val == nil {
			childSpec[k] = v
		}
	}
}

// renderTemplate renders a string template with the given data
func (f *Function) renderTemplate(tmplStr string, data interface{}) (string, error) {
	if tmplStr == "" {
		return "", nil
	}
	tmpl, err := template.New("tmpl").Parse(tmplStr)
	if err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

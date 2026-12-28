package analyze

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/jpenagg/wreckage/internal/model"
)

var secretKeyPatterns = []string{
	"SECRET",
	"PASSWORD",
	"PASSWD",
	"TOKEN",
	"API_KEY",
	"APIKEY",
	"PRIVATE_KEY",
	"ACCESS_KEY",
	"CREDENTIAL",
	"AUTH_KEY",
	"JWT",
	"DSN",
}

// DiffPodSpecs computes a semantic diff for a target container (and pod-level config refs)
// between a previous healthy PodSpec and the current failing PodSpec.
func DiffPodSpecs(
	workloadKind, workloadName string,
	containerName string,
	prevSpec, currSpec corev1.PodSpec,
	prevRevLabel, currRevLabel string,
	prevOwner, currOwner string,
) *model.RevisionDiff {
	diff := &model.RevisionDiff{
		WorkloadKind:     workloadKind,
		WorkloadName:     workloadName,
		CurrentRevision:  currRevLabel,
		PreviousRevision: prevRevLabel,
		CurrentOwner:     currOwner,
		PreviousOwner:    prevOwner,
	}

	prevC := findContainerSpec(prevSpec, containerName)
	currC := findContainerSpec(currSpec, containerName)

	if prevC == nil && currC != nil {
		diff.Changes = append(diff.Changes, model.DiffChange{
			Category: "image",
			Field:    "container." + currC.Name,
			Before:   "<not present>",
			After:    currC.Image,
			Note:     "container added",
		})
	} else if prevC != nil && currC != nil {
		// 1. Image
		if prevC.Image != currC.Image {
			diff.Changes = append(diff.Changes, model.DiffChange{
				Category: "image",
				Field:    "image",
				Before:   prevC.Image,
				After:    currC.Image,
			})
		}

		// 2. Resources (memory & cpu limits/requests)
		diffResource(diff, "resources.limits.memory", prevC.Resources.Limits.Memory(), currC.Resources.Limits.Memory())
		diffResource(diff, "resources.requests.memory", prevC.Resources.Requests.Memory(), currC.Resources.Requests.Memory())
		diffResource(diff, "resources.limits.cpu", prevC.Resources.Limits.Cpu(), currC.Resources.Limits.Cpu())
		diffResource(diff, "resources.requests.cpu", prevC.Resources.Requests.Cpu(), currC.Resources.Requests.Cpu())

		// 3. Command & Args
		prevCmd := strings.Join(prevC.Command, " ")
		currCmd := strings.Join(currC.Command, " ")
		if prevCmd != currCmd {
			diff.Changes = append(diff.Changes, model.DiffChange{
				Category: "command",
				Field:    "command",
				Before:   emptyOr(prevCmd, "<default>"),
				After:    emptyOr(currCmd, "<default>"),
			})
		}
		prevArgs := strings.Join(prevC.Args, " ")
		currArgs := strings.Join(currC.Args, " ")
		if prevArgs != currArgs {
			diff.Changes = append(diff.Changes, model.DiffChange{
				Category: "command",
				Field:    "args",
				Before:   emptyOr(prevArgs, "<none>"),
				After:    emptyOr(currArgs, "<none>"),
			})
		}

		// 4. Env vars (with secret masking)
		diffEnvVars(diff, prevC.Env, currC.Env)

		// 5. EnvFrom (ConfigMap / Secret bulk mounts)
		diffEnvFrom(diff, prevC.EnvFrom, currC.EnvFrom)

		// 6. Probes
		diffProbe(diff, "livenessProbe", prevC.LivenessProbe, currC.LivenessProbe)
		diffProbe(diff, "readinessProbe", prevC.ReadinessProbe, currC.ReadinessProbe)
		diffProbe(diff, "startupProbe", prevC.StartupProbe, currC.StartupProbe)
	}

	// 7. Pod-level ConfigMap/Secret volume references
	diffConfigVolumes(diff, prevSpec.Volumes, currSpec.Volumes)

	return diff
}

// DiffTemplateAnnotations records meaningful rollout-triggering PodTemplate annotation changes
// (such as kubectl rollout restart timestamps or Helm/Kustomize config/secret checksum hashes).
func DiffTemplateAnnotations(diff *model.RevisionDiff, prevAnn, currAnn map[string]string) {
	if diff == nil {
		return
	}
	keysSet := make(map[string]struct{})
	for k := range prevAnn {
		if isTrackedRolloutAnnotation(k) {
			keysSet[k] = struct{}{}
		}
	}
	for k := range currAnn {
		if isTrackedRolloutAnnotation(k) {
			keysSet[k] = struct{}{}
		}
	}
	if len(keysSet) == 0 {
		return
	}
	keys := make([]string, 0, len(keysSet))
	for k := range keysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pVal := prevAnn[k]
		cVal := currAnn[k]
		if pVal == cVal {
			continue
		}
		note := "config/rollout trigger changed"
		if k == "kubectl.kubernetes.io/restartedAt" {
			note = "manual rollout restart"
		}
		diff.Changes = append(diff.Changes, model.DiffChange{
			Category: "config",
			Field:    "annotation." + k,
			Before:   emptyOr(pVal, "<unset>"),
			After:    emptyOr(cVal, "<removed>"),
			Note:     note,
		})
	}
}

func isTrackedRolloutAnnotation(key string) bool {
	lower := strings.ToLower(key)
	return key == "kubectl.kubernetes.io/restartedAt" ||
		strings.Contains(lower, "checksum/") ||
		strings.Contains(lower, "config-hash") ||
		strings.Contains(lower, "secret-hash")
}

// AnnotateSuspectChanges marks diff entries that strongly correlate with the observed failure badge.
func AnnotateSuspectChanges(diff *model.RevisionDiff, badge model.StatusBadge) string {
	if diff == nil || len(diff.Changes) == 0 {
		return ""
	}

	var primaryCulprit, fallbackCulprit string
	for i := range diff.Changes {
		ch := &diff.Changes[i]
		switch badge {
		case model.BadgeOOMKilled:
			if ch.Field == "resources.limits.memory" && strings.Contains(ch.Note, "decreased") {
				ch.Suspect = true
				ch.Note = "decreased · likely culprit"
				if primaryCulprit == "" {
					primaryCulprit = fmt.Sprintf("Memory limit lowered (%s -> %s) in %s", ch.Before, ch.After, diff.CurrentRevision)
				}
			} else if ch.Category == "image" && fallbackCulprit == "" {
				fallbackCulprit = fmt.Sprintf("New container image (%s) in %s", shortImage(ch.After), diff.CurrentRevision)
			}
		case model.BadgeProbeKill, model.BadgeNotReady:
			if ch.Category == "probe" {
				ch.Suspect = true
				ch.Note = "probe tightened/changed · likely culprit"
				if primaryCulprit == "" {
					primaryCulprit = fmt.Sprintf("%s changed (%s -> %s) in %s", ch.Field, ch.Before, ch.After, diff.CurrentRevision)
				}
			} else if ch.Category == "image" && fallbackCulprit == "" {
				fallbackCulprit = fmt.Sprintf("Image updated to %s in %s", shortImage(ch.After), diff.CurrentRevision)
			}
		case model.BadgeImagePull:
			if ch.Category == "image" {
				ch.Suspect = true
				ch.Note = "tag/digest changed · likely culprit"
				if primaryCulprit == "" {
					primaryCulprit = fmt.Sprintf("Image changed (%s -> %s) in %s", shortImage(ch.Before), shortImage(ch.After), diff.CurrentRevision)
				}
			}
		case model.BadgeConfigErr:
			if ch.Category == "env" || ch.Category == "config" {
				ch.Suspect = true
				if ch.Note == "" {
					ch.Note = "config/env changed · likely culprit"
				}
				if primaryCulprit == "" {
					primaryCulprit = fmt.Sprintf("Config/env %s changed in %s", ch.Field, diff.CurrentRevision)
				}
			}
		case model.BadgePending:
			if strings.HasPrefix(ch.Field, "resources.requests.") && strings.Contains(ch.Note, "increased") {
				ch.Suspect = true
				ch.Note = "increased · likely culprit"
				if primaryCulprit == "" {
					primaryCulprit = fmt.Sprintf("%s raised (%s -> %s) in %s", ch.Field, ch.Before, ch.After, diff.CurrentRevision)
				}
			}
		case model.BadgeCrashLoop, model.BadgeTerminated:
			if ch.Category == "command" || ch.Category == "env" {
				ch.Suspect = true
				if primaryCulprit == "" {
					primaryCulprit = fmt.Sprintf("%s changed (%s -> %s) in %s", ch.Field, shortVal(ch.Before), shortVal(ch.After), diff.CurrentRevision)
				}
			} else if ch.Category == "image" {
				ch.Suspect = true
				if fallbackCulprit == "" {
					fallbackCulprit = fmt.Sprintf("Image changed (%s -> %s) in %s", shortImage(ch.Before), shortImage(ch.After), diff.CurrentRevision)
				}
			}
		}
	}

	if primaryCulprit != "" {
		return primaryCulprit
	}
	return fallbackCulprit
}

func findContainerSpec(spec corev1.PodSpec, name string) *corev1.Container {
	if name == "" {
		if len(spec.Containers) > 0 {
			return &spec.Containers[0]
		}
		return nil
	}
	for i := range spec.Containers {
		if spec.Containers[i].Name == name {
			return &spec.Containers[i]
		}
	}
	for i := range spec.InitContainers {
		if spec.InitContainers[i].Name == name {
			return &spec.InitContainers[i]
		}
	}
	return nil
}

func diffResource(diff *model.RevisionDiff, field string, prev, curr *resource.Quantity) {
	prevZero := prev == nil || prev.IsZero()
	currZero := curr == nil || curr.IsZero()
	if prevZero && currZero {
		return
	}

	note := ""
	if !prevZero && !currZero {
		cmp := curr.Cmp(*prev)
		if cmp == 0 {
			return
		}
		if cmp < 0 {
			note = "decreased"
		} else {
			note = "increased"
		}
	} else if prevZero && !currZero {
		note = "added"
	} else {
		note = "removed"
	}

	prevStr := "<unset>"
	currStr := "<unset>"
	if !prevZero {
		prevStr = prev.String()
	}
	if !currZero {
		currStr = curr.String()
	}

	diff.Changes = append(diff.Changes, model.DiffChange{
		Category: "resources",
		Field:    field,
		Before:   prevStr,
		After:    currStr,
		Note:     note,
	})
}

func diffEnvVars(diff *model.RevisionDiff, prev, curr []corev1.EnvVar) {
	prevMap := make(map[string]corev1.EnvVar, len(prev))
	currMap := make(map[string]corev1.EnvVar, len(curr))
	keysSet := make(map[string]struct{}, len(prev)+len(curr))

	for _, e := range prev {
		prevMap[e.Name] = e
		keysSet[e.Name] = struct{}{}
	}
	for _, e := range curr {
		currMap[e.Name] = e
		keysSet[e.Name] = struct{}{}
	}

	keys := make([]string, 0, len(keysSet))
	for k := range keysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		p, hasP := prevMap[k]
		c, hasC := currMap[k]
		pVal, pMasked := formatEnvValue(k, p, hasP)
		cVal, cMasked := formatEnvValue(k, c, hasC)

		if hasP && hasC && envEqual(p, c) {
			continue
		}

		note := ""
		if pMasked || cMasked {
			note = "secret value masked"
		}
		if !hasP {
			pVal = "<unset>"
			if note == "" {
				note = "added"
			}
		}
		if !hasC {
			cVal = "<removed>"
			if note == "" {
				note = "removed"
			}
		}

		diff.Changes = append(diff.Changes, model.DiffChange{
			Category: "env",
			Field:    "env." + k,
			Before:   pVal,
			After:    cVal,
			Note:     note,
		})
	}
}

func envEqual(a, b corev1.EnvVar) bool {
	if a.Value != b.Value {
		return false
	}
	return formatEnvSource(a.ValueFrom) == formatEnvSource(b.ValueFrom)
}

func formatEnvValue(key string, e corev1.EnvVar, present bool) (string, bool) {
	if !present {
		return "<unset>", false
	}
	if e.ValueFrom != nil {
		masked := e.ValueFrom.SecretKeyRef != nil
		return formatEnvSource(e.ValueFrom), masked
	}
	if looksLikeSecret(key) && e.Value != "" {
		return "••••••••", true
	}
	return fmt.Sprintf("%q", e.Value), false
}

func formatEnvSource(src *corev1.EnvVarSource) string {
	if src == nil {
		return ""
	}
	if src.SecretKeyRef != nil {
		return fmt.Sprintf("secret:%s/%s", src.SecretKeyRef.Name, src.SecretKeyRef.Key)
	}
	if src.ConfigMapKeyRef != nil {
		return fmt.Sprintf("configmap:%s/%s", src.ConfigMapKeyRef.Name, src.ConfigMapKeyRef.Key)
	}
	if src.FieldRef != nil {
		return fmt.Sprintf("fieldRef:%s", src.FieldRef.FieldPath)
	}
	if src.ResourceFieldRef != nil {
		return fmt.Sprintf("resourceFieldRef:%s", src.ResourceFieldRef.Resource)
	}
	return "<valueFrom>"
}

func looksLikeSecret(key string) bool {
	upper := strings.ToUpper(key)
	for _, pat := range secretKeyPatterns {
		if strings.Contains(upper, pat) {
			return true
		}
	}
	return false
}

func diffEnvFrom(diff *model.RevisionDiff, prev, curr []corev1.EnvFromSource) {
	pStr := strings.Join(formatEnvFromList(prev), ", ")
	cStr := strings.Join(formatEnvFromList(curr), ", ")
	if pStr != cStr {
		diff.Changes = append(diff.Changes, model.DiffChange{
			Category: "config",
			Field:    "envFrom",
			Before:   emptyOr(pStr, "<none>"),
			After:    emptyOr(cStr, "<none>"),
		})
	}
}

func formatEnvFromList(list []corev1.EnvFromSource) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if item.ConfigMapRef != nil {
			out = append(out, "configmap:"+item.ConfigMapRef.Name)
		}
		if item.SecretRef != nil {
			out = append(out, "secret:"+item.SecretRef.Name)
		}
	}
	sort.Strings(out)
	return out
}

func diffProbe(diff *model.RevisionDiff, name string, prev, curr *corev1.Probe) {
	pStr := formatProbe(prev)
	cStr := formatProbe(curr)
	if pStr == cStr {
		return
	}
	diff.Changes = append(diff.Changes, model.DiffChange{
		Category: "probe",
		Field:    name,
		Before:   pStr,
		After:    cStr,
	})
}

func formatProbe(p *corev1.Probe) string {
	if p == nil {
		return "<none>"
	}
	target := "unknown"
	switch {
	case p.HTTPGet != nil:
		target = fmt.Sprintf("http %s:%s", p.HTTPGet.Path, p.HTTPGet.Port.String())
	case p.TCPSocket != nil:
		target = fmt.Sprintf("tcp :%s", p.TCPSocket.Port.String())
	case p.Exec != nil:
		target = fmt.Sprintf("exec %q", strings.Join(p.Exec.Command, " "))
	case p.GRPC != nil:
		target = fmt.Sprintf("grpc :%d", p.GRPC.Port)
	}
	timeout := p.TimeoutSeconds
	if timeout == 0 {
		timeout = 1
	}
	period := p.PeriodSeconds
	if period == 0 {
		period = 10
	}
	threshold := p.FailureThreshold
	if threshold == 0 {
		threshold = 3
	}
	return fmt.Sprintf("%s (timeout=%ds period=%ds fail=%d)", target, timeout, period, threshold)
}

func diffConfigVolumes(diff *model.RevisionDiff, prev, curr []corev1.Volume) {
	pMap := volumeConfigRefs(prev)
	cMap := volumeConfigRefs(curr)
	keysSet := make(map[string]struct{}, len(pMap)+len(cMap))
	for k := range pMap {
		keysSet[k] = struct{}{}
	}
	for k := range cMap {
		keysSet[k] = struct{}{}
	}
	keys := make([]string, 0, len(keysSet))
	for k := range keysSet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		pVal := emptyOr(pMap[k], "<removed>")
		cVal := emptyOr(cMap[k], "<removed>")
		if pMap[k] == cMap[k] {
			continue
		}
		if _, ok := pMap[k]; !ok {
			pVal = "<unset>"
		}
		diff.Changes = append(diff.Changes, model.DiffChange{
			Category: "config",
			Field:    "volume." + k,
			Before:   pVal,
			After:    cVal,
		})
	}
}

func volumeConfigRefs(vols []corev1.Volume) map[string]string {
	m := make(map[string]string)
	for _, v := range vols {
		if v.ConfigMap != nil {
			m[v.Name] = "configmap:" + v.ConfigMap.Name
		} else if v.Secret != nil {
			m[v.Name] = "secret:" + v.Secret.SecretName
		}
	}
	return m
}

func emptyOr(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func shortImage(img string) string {
	if idx := strings.LastIndex(img, "/"); idx >= 0 && idx+1 < len(img) {
		return img[idx+1:]
	}
	return img
}

func shortVal(v string) string {
	runes := []rune(v)
	if len(runes) > 40 {
		return string(runes[:37]) + "..."
	}
	return v
}

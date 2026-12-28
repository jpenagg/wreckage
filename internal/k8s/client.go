package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/jpenagg/wreckage/internal/analyze"
	"github.com/jpenagg/wreckage/internal/model"
)

const defaultLogTailLines int64 = 200

// LiveProvider reads live cluster state via read-only Kubernetes API calls.
type LiveProvider struct {
	clientset kubernetes.Interface
	info      model.ClusterInfo
}

// ClientOptions controls how the Kubernetes client connects.
type ClientOptions struct {
	Kubeconfig    string
	Context       string
	Namespace     string
	AllNamespaces bool
}

// NewLiveProvider constructs a read-only Kubernetes provider from kubeconfig or in-cluster config.
func NewLiveProvider(opts ClientOptions) (*LiveProvider, error) {
	loadingRules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.Kubeconfig != "" {
		loadingRules.ExplicitPath = opts.Kubeconfig
	}

	overrides := &clientcmd.ConfigOverrides{}
	if opts.Context != "" {
		overrides.CurrentContext = opts.Context
	}

	kubeConfig := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loadingRules, overrides)
	restCfg, err := kubeConfig.ClientConfig()
	info := model.ClusterInfo{
		Kubeconfig: opts.Kubeconfig,
	}

	if err != nil {
		if opts.Kubeconfig != "" {
			return nil, fmt.Errorf("loading kubeconfig %q: %w", opts.Kubeconfig, err)
		}
		// Fall back to in-cluster config if running inside a pod.
		inClusterCfg, inErr := rest.InClusterConfig()
		if inErr != nil {
			return nil, fmt.Errorf("could not load kubeconfig (%w) or in-cluster config (%v)", err, inErr)
		}
		restCfg = inClusterCfg
		info.Context = "in-cluster"
		info.Cluster = restCfg.Host
	} else {
		rawCfg, rawErr := kubeConfig.RawConfig()
		if rawErr == nil {
			ctxName := rawCfg.CurrentContext
			if opts.Context != "" {
				ctxName = opts.Context
			}
			info.Context = ctxName
			if c, ok := rawCfg.Contexts[ctxName]; ok {
				info.Cluster = c.Cluster
			}
		}
		if info.Context == "" {
			info.Context = "in-cluster"
			info.Cluster = restCfg.Host
		}
		if !opts.AllNamespaces && opts.Namespace == "" {
			if ns, _, nsErr := kubeConfig.Namespace(); nsErr == nil && ns != "" {
				info.Namespace = ns
			}
		}
	}

	if opts.AllNamespaces {
		info.Namespace = ""
	} else if opts.Namespace != "" {
		info.Namespace = opts.Namespace
	}

	restCfg.QPS = 50
	restCfg.Burst = 100
	restCfg.Timeout = 15 * time.Second

	cs, err := kubernetes.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes client: %w", err)
	}

	return &LiveProvider{
		clientset: cs,
		info:      info,
	}, nil
}

func (p *LiveProvider) ContextInfo() model.ClusterInfo {
	return p.info
}

func (p *LiveProvider) ListNamespaces(ctx context.Context) ([]string, error) {
	nsList, err := p.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		if p.info.Namespace != "" {
			return []string{p.info.Namespace}, nil
		}
		return []string{"default"}, nil
	}
	names := make([]string, 0, len(nsList.Items))
	for _, ns := range nsList.Items {
		names = append(names, ns.Name)
	}
	sort.Strings(names)
	return names, nil
}

func (p *LiveProvider) ListIncidents(ctx context.Context, namespace string) ([]model.Incident, error) {
	now := time.Now()
	// ResourceVersion="0" serves from the apiserver's watch cache instead of forcing an etcd quorum read.
	podList, err := p.clientset.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{ResourceVersion: "0"})
	if err != nil {
		return nil, fmt.Errorf("listing pods: %w", err)
	}

	type workloadGroup struct {
		representative *corev1.Pod
		affectedPods   int
		totalRestarts  int32
		bestScore      int64
	}

	groups := make(map[string]*workloadGroup)
	var groupOrder []string

	// Scan by pointer index (avoids copying huge corev1.Pod structs) and collapse multi-replica
	// failures per workload BEFORE fetching logs, events, or nodes.
	for i := range podList.Items {
		pod := &podList.Items[i]
		if !analyze.IsUnhealthy(pod, now) {
			continue
		}

		key := podWorkloadGroupKey(pod)
		restarts, score := podUrgencyScore(pod)

		g, ok := groups[key]
		if !ok {
			groups[key] = &workloadGroup{
				representative: pod,
				affectedPods:   1,
				totalRestarts:  restarts,
				bestScore:      score,
			}
			groupOrder = append(groupOrder, key)
		} else {
			g.affectedPods++
			g.totalRestarts += restarts
			if score > g.bestScore {
				g.representative = pod
				g.bestScore = score
			}
		}
	}

	if len(groupOrder) == 0 {
		return nil, nil
	}

	// Track only the exact namespaces, owner kinds, and nodes actually needed.
	namespacesSeen := make(map[string]struct{})
	needRS := make(map[string]bool)
	needCR := make(map[string]bool)
	nodeNamesSeen := make(map[string]struct{})

	for _, key := range groupOrder {
		pod := groups[key].representative
		namespacesSeen[pod.Namespace] = struct{}{}
		if pod.Spec.NodeName != "" {
			nodeNamesSeen[pod.Spec.NodeName] = struct{}{}
		}
		if owner := controllerOwnerRef(pod.OwnerReferences); owner != nil {
			switch owner.Kind {
			case "ReplicaSet":
				needRS[pod.Namespace] = true
			case "StatefulSet", "DaemonSet":
				needCR[pod.Namespace] = true
			}
		}
	}

	// Fetch Events (server-side filtered to Pod), ReplicaSets, ControllerRevisions, and Nodes IN PARALLEL.
	var (
		mu          sync.Mutex
		eventsByPod = make(map[string][]corev1.Event)
		rsByNS      = make(map[string][]appsv1.ReplicaSet)
		revByNS     = make(map[string][]appsv1.ControllerRevision)
		nodeCache   = make(map[string]*model.NodeInfo, len(nodeNamesSeen))
		fetchWG     sync.WaitGroup
		fetchSem    = make(chan struct{}, 8)
	)

	runTask := func(fn func()) {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			select {
			case fetchSem <- struct{}{}:
				defer func() { <-fetchSem }()
			case <-ctx.Done():
				return
			}
			fn()
		}()
	}

	for ns := range namespacesSeen {
		ns := ns
		runTask(func() {
			evList, err := p.clientset.CoreV1().Events(ns).List(ctx, metav1.ListOptions{
				FieldSelector:   "involvedObject.kind=Pod",
				ResourceVersion: "0",
			})
			if err != nil {
				return
			}
			mu.Lock()
			for _, ev := range evList.Items {
				if ev.InvolvedObject.Kind == "Pod" {
					key := ev.Namespace + "/" + ev.InvolvedObject.Name
					eventsByPod[key] = append(eventsByPod[key], ev)
				}
			}
			mu.Unlock()
		})

		if needRS[ns] {
			runTask(func() {
				if rsList, err := p.clientset.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{ResourceVersion: "0"}); err == nil {
					mu.Lock()
					rsByNS[ns] = rsList.Items
					mu.Unlock()
				}
			})
		}

		if needCR[ns] {
			runTask(func() {
				if crList, err := p.clientset.AppsV1().ControllerRevisions(ns).List(ctx, metav1.ListOptions{ResourceVersion: "0"}); err == nil {
					mu.Lock()
					revByNS[ns] = crList.Items
					mu.Unlock()
				}
			})
		}
	}

	for nodeName := range nodeNamesSeen {
		nodeName := nodeName
		runTask(func() {
			if node, err := p.clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{}); err == nil {
				info := summarizeNode(node)
				mu.Lock()
				nodeCache[nodeName] = info
				mu.Unlock()
			}
		})
	}
	fetchWG.Wait()

	// Build incidents concurrently for only the representative pod per workload (avoids N+1 log storms).
	incidents := make([]model.Incident, len(groupOrder))
	logSem := make(chan struct{}, 8)
	var wg sync.WaitGroup

	for i, key := range groupOrder {
		g := groups[key]
		wg.Add(1)
		go func(idx int, grp *workloadGroup) {
			defer wg.Done()
			select {
			case logSem <- struct{}{}:
				defer func() { <-logSem }()
			case <-ctx.Done():
				return
			}

			pod := grp.representative
			inc := p.buildIncident(ctx, pod, eventsByPod[pod.Namespace+"/"+pod.Name], rsByNS[pod.Namespace], revByNS[pod.Namespace], nodeCache[pod.Spec.NodeName])
			inc.AffectedPods = grp.affectedPods
			if grp.totalRestarts > inc.Restarts {
				inc.Restarts = grp.totalRestarts
			}
			incidents[idx] = inc
		}(i, g)
	}
	wg.Wait()

	// Filter out any zero entries if ctx was canceled before some workers started.
	if ctx.Err() != nil {
		filtered := incidents[:0]
		for _, inc := range incidents {
			if inc.ID != "" {
				filtered = append(filtered, inc)
			}
		}
		incidents = filtered
	}

	sortIncidents(incidents)
	return incidents, nil
}

func controllerOwnerRef(refs []metav1.OwnerReference) *metav1.OwnerReference {
	if len(refs) == 0 {
		return nil
	}
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	return &refs[0]
}

func podWorkloadGroupKey(pod *corev1.Pod) string {
	if ref := controllerOwnerRef(pod.OwnerReferences); ref != nil {
		return pod.Namespace + "/" + ref.Kind + "/" + ref.Name
	}
	return pod.Namespace + "/Pod/" + pod.Name
}

func podUrgencyScore(pod *corev1.Pod) (int32, int64) {
	var restarts int32
	var latestUnix int64
	scan := func(list []corev1.ContainerStatus) {
		for i := range list {
			cs := &list[i]
			restarts += cs.RestartCount
			if term := cs.LastTerminationState.Terminated; term != nil && !term.FinishedAt.IsZero() {
				if u := term.FinishedAt.Unix(); u > latestUnix {
					latestUnix = u
				}
			}
		}
	}
	scan(pod.Status.InitContainerStatuses)
	scan(pod.Status.ContainerStatuses)
	return restarts, latestUnix + int64(restarts)*10
}

func (p *LiveProvider) buildIncident(
	ctx context.Context,
	pod *corev1.Pod,
	events []corev1.Event,
	replicaSets []appsv1.ReplicaSet,
	revisions []appsv1.ControllerRevision,
	nodeInfo *model.NodeInfo,
) model.Incident {
	target, _ := analyze.SelectTargetContainer(pod)
	containerName := ""
	if target != nil {
		containerName = target.Name
	} else if len(pod.Spec.Containers) > 0 {
		containerName = pod.Spec.Containers[0].Name
	}

	workloadKind, workloadName, diff := resolveRevisionDiff(pod, containerName, replicaSets, revisions)
	severity, badge, diag := analyze.DiagnosePod(pod, target, events, nodeInfo, diff)
	timeline := analyze.BuildTimeline(pod, events, nodeInfo)

	var restarts int32
	var lastRestart time.Time
	scanStatuses := func(list []corev1.ContainerStatus) {
		for i := range list {
			cs := &list[i]
			restarts += cs.RestartCount
			if term := cs.LastTerminationState.Terminated; term != nil && !term.FinishedAt.IsZero() {
				if term.FinishedAt.Time.After(lastRestart) {
					lastRestart = term.FinishedAt.Time
				}
			}
		}
	}
	scanStatuses(pod.Status.InitContainerStatuses)
	scanStatuses(pod.Status.ContainerStatuses)

	// Try previous logs first only when the target container itself has restarted; fall back cleanly to current logs
	// (including when containerd returns an HTTP 200 "unable to retrieve container logs" stub).
	var targetRestarts int32
	if target != nil {
		targetRestarts = target.RestartCount
	}
	var logs model.LogBundle
	if containerName != "" {
		if targetRestarts > 0 {
			logs, _ = p.FetchLogs(ctx, pod.Namespace, pod.Name, containerName, true, defaultLogTailLines)
			if len(logs.Lines) == 0 || isUnavailableLogStub(logs) {
				if curLogs, curErr := p.FetchLogs(ctx, pod.Namespace, pod.Name, containerName, false, defaultLogTailLines); curErr == nil && len(curLogs.Lines) > 0 && !isUnavailableLogStub(curLogs) {
					logs = curLogs
				}
			}
		} else {
			logs, _ = p.FetchLogs(ctx, pod.Namespace, pod.Name, containerName, false, defaultLogTailLines)
		}
	}

	serviceName := workloadName
	if serviceName == "" {
		serviceName = pod.Name
	}

	kubectl := p.info.KubectlPrefix()
	var proposed []model.ProposedAction
	if workloadKind == "Deployment" && diff != nil && len(diff.Changes) > 0 {
		proposed = append(proposed, model.ProposedAction{
			Title:   fmt.Sprintf("Rollback Deployment/%s to previous revision", workloadName),
			Command: fmt.Sprintf("%s rollout undo deployment/%s -n %s", kubectl, workloadName, pod.Namespace),
			Risk:    "medium",
			Reason:  "Reverts changes introduced in " + diff.CurrentRevision,
			Source:  "diagnosis",
		})
	}
	if badge == model.BadgeOOMKilled || badge == model.BadgeCrashLoop || badge == model.BadgeProbeKill {
		proposed = append(proposed, model.ProposedAction{
			Title:   fmt.Sprintf("Describe pod %s", pod.Name),
			Command: fmt.Sprintf("%s describe pod %s -n %s", kubectl, pod.Name, pod.Namespace),
			Risk:    "low",
			Reason:  "Inspect full raw Kubernetes pod spec and events",
			Source:  "diagnosis",
		})
	}

	return model.Incident{
		ID:              pod.Namespace + "/" + pod.Name,
		Service:         serviceName,
		Namespace:       pod.Namespace,
		PodName:         pod.Name,
		ContainerName:   containerName,
		WorkloadKind:    workloadKind,
		WorkloadName:    workloadName,
		Severity:        severity,
		Badge:           badge,
		Phase:           string(pod.Status.Phase),
		Restarts:        restarts,
		LastRestartAt:   lastRestart,
		PodCreatedAt:    pod.CreationTimestamp.Time,
		Sources:         []string{"kubernetes"},
		NodeName:        pod.Spec.NodeName,
		NodeInfo:        nodeInfo,
		Containers:      summarizeContainers(pod),
		Diagnosis:       diag,
		RevisionDiff:    diff,
		Timeline:        timeline,
		Logs:            logs,
		ProposedActions: proposed,
	}
}

func (p *LiveProvider) FetchLogs(ctx context.Context, namespace, pod, container string, previous bool, tailLines int64) (model.LogBundle, error) {
	source := "current"
	if previous {
		source = "previous"
	}
	if tailLines <= 0 {
		tailLines = defaultLogTailLines
	}

	req := p.clientset.CoreV1().Pods(namespace).GetLogs(pod, &corev1.PodLogOptions{
		Container:  container,
		Previous:   previous,
		TailLines:  &tailLines,
		Timestamps: true,
	})

	stream, err := req.Stream(ctx)
	if err != nil {
		return model.LogBundle{
			Source:    source,
			Container: container,
			Error:     err.Error(),
		}, err
	}
	defer stream.Close()

	data, err := io.ReadAll(io.LimitReader(stream, 512*1024))
	if err != nil {
		return model.LogBundle{
			Source:    source,
			Container: container,
			Error:     err.Error(),
		}, err
	}

	return model.LogBundle{
		Source:    source,
		Container: container,
		Lines:     analyze.ParseLogs(string(data)),
	}, nil
}

func resolveRevisionDiff(
	pod *corev1.Pod,
	containerName string,
	replicaSets []appsv1.ReplicaSet,
	revisions []appsv1.ControllerRevision,
) (string, string, *model.RevisionDiff) {
	owner := controllerOwnerRef(pod.OwnerReferences)
	if owner == nil {
		return "Pod", pod.Name, &model.RevisionDiff{
			WorkloadKind:     "Pod",
			WorkloadName:     pod.Name,
			NoPreviousReason: "Standalone pod (no Deployment/StatefulSet owner to diff against).",
		}
	}

	switch owner.Kind {
	case "ReplicaSet":
		var currRS *appsv1.ReplicaSet
		for i := range replicaSets {
			if replicaSets[i].Name == owner.Name {
				currRS = &replicaSets[i]
				break
			}
		}
		if currRS == nil {
			return "ReplicaSet", owner.Name, &model.RevisionDiff{
				WorkloadKind:     "ReplicaSet",
				WorkloadName:     owner.Name,
				NoPreviousReason: "Owning ReplicaSet not found or inaccessible.",
			}
		}

		// Find parent Deployment if present.
		deployName := ""
		if rsOwner := controllerOwnerRef(currRS.OwnerReferences); rsOwner != nil && rsOwner.Kind == "Deployment" {
			deployName = rsOwner.Name
		} else {
			for _, ref := range currRS.OwnerReferences {
				if ref.Kind == "Deployment" {
					deployName = ref.Name
					break
				}
			}
		}
		if deployName == "" {
			return "ReplicaSet", currRS.Name, &model.RevisionDiff{
				WorkloadKind:     "ReplicaSet",
				WorkloadName:     currRS.Name,
				NoPreviousReason: "ReplicaSet is not owned by a Deployment.",
			}
		}

		var siblings []*appsv1.ReplicaSet
		for i := range replicaSets {
			rs := &replicaSets[i]
			for _, ref := range rs.OwnerReferences {
				if ref.Kind == "Deployment" && ref.Name == deployName {
					siblings = append(siblings, rs)
					break
				}
			}
		}

		sort.Slice(siblings, func(i, j int) bool {
			return rsRevisionNumber(siblings[i]) > rsRevisionNumber(siblings[j])
		})

		currRev := rsRevisionNumber(currRS)
		var prevRS *appsv1.ReplicaSet
		for _, rs := range siblings {
			if rs.Name == currRS.Name {
				continue
			}
			rev := rsRevisionNumber(rs)
			if currRev == 0 || rev < currRev {
				prevRS = rs
				break
			}
		}

		if prevRS == nil {
			return "Deployment", deployName, &model.RevisionDiff{
				WorkloadKind:     "Deployment",
				WorkloadName:     deployName,
				CurrentRevision:  formatRevLabel(currRev),
				CurrentOwner:     currRS.Name,
				NoPreviousReason: "Only one ReplicaSet revision exists for this Deployment.",
			}
		}

		prevRev := rsRevisionNumber(prevRS)
		diff := analyze.DiffPodSpecs(
			"Deployment", deployName,
			containerName,
			prevRS.Spec.Template.Spec, currRS.Spec.Template.Spec,
			formatRevLabel(prevRev), formatRevLabel(currRev),
			prevRS.Name, currRS.Name,
		)
		analyze.DiffTemplateAnnotations(diff, prevRS.Spec.Template.Annotations, currRS.Spec.Template.Annotations)
		return "Deployment", deployName, diff

	case "StatefulSet", "DaemonSet":
		var owned []*appsv1.ControllerRevision
		for i := range revisions {
			cr := &revisions[i]
			for _, ref := range cr.OwnerReferences {
				if ref.Kind == owner.Kind && ref.Name == owner.Name {
					owned = append(owned, cr)
					break
				}
			}
		}
		sort.Slice(owned, func(i, j int) bool {
			return owned[i].Revision > owned[j].Revision
		})
		if len(owned) < 2 {
			return owner.Kind, owner.Name, &model.RevisionDiff{
				WorkloadKind:     owner.Kind,
				WorkloadName:     owner.Name,
				NoPreviousReason: fmt.Sprintf("Only %d ControllerRevision(s) found for %s/%s.", len(owned), owner.Kind, owner.Name),
			}
		}
		currSpec, okCurr := extractPodSpecFromRevision(owned[0])
		prevSpec, okPrev := extractPodSpecFromRevision(owned[1])
		if !okCurr || !okPrev {
			return owner.Kind, owner.Name, &model.RevisionDiff{
				WorkloadKind:     owner.Kind,
				WorkloadName:     owner.Name,
				NoPreviousReason: "Could not decode PodSpec template from ControllerRevision patch.",
			}
		}
		diff := analyze.DiffPodSpecs(
			owner.Kind, owner.Name,
			containerName,
			prevSpec, currSpec,
			fmt.Sprintf("rev %d", owned[1].Revision),
			fmt.Sprintf("rev %d", owned[0].Revision),
			owned[1].Name, owned[0].Name,
		)
		return owner.Kind, owner.Name, diff

	default:
		return owner.Kind, owner.Name, &model.RevisionDiff{
			WorkloadKind:     owner.Kind,
			WorkloadName:     owner.Name,
			NoPreviousReason: fmt.Sprintf("Revision diff not applicable for %s workloads.", owner.Kind),
		}
	}
}

func rsRevisionNumber(rs *appsv1.ReplicaSet) int64 {
	if rs == nil || rs.Annotations == nil {
		return 0
	}
	v, err := strconv.ParseInt(rs.Annotations["deployment.kubernetes.io/revision"], 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func formatRevLabel(rev int64) string {
	if rev <= 0 {
		return "unknown rev"
	}
	return fmt.Sprintf("rev %d", rev)
}

func extractPodSpecFromRevision(cr *appsv1.ControllerRevision) (corev1.PodSpec, bool) {
	if cr == nil || len(cr.Data.Raw) == 0 {
		return corev1.PodSpec{}, false
	}
	var wrapper struct {
		Spec struct {
			Template corev1.PodTemplateSpec `json:"template"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(cr.Data.Raw, &wrapper); err != nil {
		return corev1.PodSpec{}, false
	}
	if len(wrapper.Spec.Template.Spec.Containers) == 0 {
		return corev1.PodSpec{}, false
	}
	return wrapper.Spec.Template.Spec, true
}

func summarizeNode(node *corev1.Node) *model.NodeInfo {
	if node == nil {
		return nil
	}
	info := &model.NodeInfo{
		Name:           node.Name,
		Unschedulable:  node.Spec.Unschedulable,
		KubeletVersion: node.Status.NodeInfo.KubeletVersion,
		InstanceType:   node.Labels["node.kubernetes.io/instance-type"],
		Zone:           node.Labels["topology.kubernetes.io/zone"],
		AllocatableCPU: node.Status.Allocatable.Cpu().String(),
		AllocatableMem: node.Status.Allocatable.Memory().String(),
	}

	for _, c := range node.Status.Conditions {
		info.Conditions = append(info.Conditions, model.NodeCondition{
			Type:    string(c.Type),
			Status:  string(c.Status),
			Reason:  c.Reason,
			Message: c.Message,
		})
		if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
			info.Ready = true
		}
		if c.Type != corev1.NodeReady && c.Status == corev1.ConditionTrue {
			info.Pressures = append(info.Pressures, string(c.Type))
		}
	}
	return info
}

func summarizeContainers(pod *corev1.Pod) []model.ContainerSummary {
	specMap := make(map[string]corev1.Container, len(pod.Spec.Containers)+len(pod.Spec.InitContainers))
	for _, c := range pod.Spec.InitContainers {
		specMap[c.Name] = c
	}
	for _, c := range pod.Spec.Containers {
		specMap[c.Name] = c
	}

	build := func(cs corev1.ContainerStatus, init bool) model.ContainerSummary {
		spec := specMap[cs.Name]
		state := "Unknown"
		switch {
		case cs.State.Running != nil:
			state = "Running"
		case cs.State.Waiting != nil:
			state = "Waiting (" + cs.State.Waiting.Reason + ")"
		case cs.State.Terminated != nil:
			state = fmt.Sprintf("Terminated (%s, exit %d)", cs.State.Terminated.Reason, cs.State.Terminated.ExitCode)
		}

		var lastCode *int32
		lastReason := ""
		if cs.LastTerminationState.Terminated != nil {
			code := cs.LastTerminationState.Terminated.ExitCode
			lastCode = &code
			lastReason = cs.LastTerminationState.Terminated.Reason
		}

		return model.ContainerSummary{
			Name:          cs.Name,
			Image:         cs.Image,
			Ready:         cs.Ready,
			Init:          init,
			Restarts:      cs.RestartCount,
			State:         state,
			LastExitCode:  lastCode,
			LastReason:    lastReason,
			CPURequest:    qtyOrDash(spec.Resources.Requests.Cpu()),
			CPULimit:      qtyOrDash(spec.Resources.Limits.Cpu()),
			MemoryRequest: qtyOrDash(spec.Resources.Requests.Memory()),
			MemoryLimit:   qtyOrDash(spec.Resources.Limits.Memory()),
		}
	}

	var out []model.ContainerSummary
	for _, cs := range pod.Status.InitContainerStatuses {
		out = append(out, build(cs, true))
	}
	for _, cs := range pod.Status.ContainerStatuses {
		out = append(out, build(cs, false))
	}
	return out
}

func qtyOrDash(q interface {
	IsZero() bool
	String() string
}) string {
	if q == nil || q.IsZero() {
		return "-"
	}
	return q.String()
}

func sortIncidents(incidents []model.Incident) {
	sort.SliceStable(incidents, func(i, j int) bool {
		if incidents[i].Severity != incidents[j].Severity {
			return incidents[i].Severity > incidents[j].Severity
		}
		ti := incidentActivityTime(incidents[i])
		tj := incidentActivityTime(incidents[j])
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return strings.Compare(incidents[i].ID, incidents[j].ID) < 0
	})
}

func incidentActivityTime(inc model.Incident) time.Time {
	if !inc.LastRestartAt.IsZero() {
		return inc.LastRestartAt
	}
	return inc.PodCreatedAt
}

func isUnavailableLogStub(b model.LogBundle) bool {
	if len(b.Lines) != 1 {
		return false
	}
	return strings.Contains(strings.ToLower(b.Lines[0].Text), "unable to retrieve container logs")
}

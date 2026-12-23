package inventory

// ResourceKey identifies one workload independently of the exporting hub.
type ResourceKey struct{ ClusterID, Kind, Namespace, Name string }
type Ownership struct {
	Key                          ResourceKey
	ResourceUID, Tenant, Project string
	HasProject                   bool
	TargetObservedAt             int64
}

// Fresh checks target liveness independently of management relists. The
// operator renews every 20s; expire after three missed observations.
func (o Ownership) Fresh(now int64) bool {
	return o.TargetObservedAt > 0 && o.TargetObservedAt <= now && now-o.TargetObservedAt < 60
}

// Ownerships returns a read-only slice of the snapshot's unambiguous claims.
func (s *Snapshot) Ownerships() []Ownership { return s.ownerships }

func buildOwnerships(objects []Object) []Ownership {
	claims := make(map[ResourceKey]Ownership)
	for _, o := range objects {
		if o.HostingClusterID == "" || o.Tenant == "" {
			continue
		}
		key := ResourceKey{ClusterID: o.HostingClusterID}
		switch o.Kind {
		case KindComputeInstances:
			key.Kind, key.Namespace, key.Name = "virtualmachine", o.VMNamespace, o.VMName
		case KindVolumes:
			key.Kind, key.Namespace, key.Name = "persistentvolumeclaim", o.Namespace, o.Name
		case KindClusterOrders:
			key.Kind, key.Namespace, key.Name = "hostedcluster", o.HostedNamespace, o.HostedCluster
		}
		if key.Namespace == "" || key.Name == "" {
			continue
		}
		claim := Ownership{Key: key, TargetObservedAt: o.TargetObservedAt, ResourceUID: o.ResourceUID, Tenant: o.Tenant, Project: o.Project, HasProject: o.HasProject}
		if prior, ok := claims[key]; ok && prior != claim { // Keep conflicts suppressed even if either claim repeats.
			claims[key] = Ownership{}
			continue
		}
		claims[key] = claim
	}
	result := make([]Ownership, 0, len(claims))
	for _, claim := range claims {
		if claim.Tenant != "" {
			result = append(result, claim)
		}
	}
	return result
}

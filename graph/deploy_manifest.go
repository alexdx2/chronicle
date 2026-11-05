package graph

import "github.com/alexdx2/chronicle-core/manifestkind"

// IsDeployManifest reports whether p declares a deployment of a service
// (fly.toml, docker-compose, Dockerfile, k8s) rather than the service itself.
func IsDeployManifest(p string) bool { return manifestkind.IsDeploy(p) }

// IsPackageManifest reports whether p declares a package or application —
// the file a service node is anchored to.
func IsPackageManifest(p string) bool { return manifestkind.IsPackage(p) }

// InfraTypeForDeployName returns the infra node type a deploy-declared name
// stands for ("postgres" → database), or "" for an application.
func InfraTypeForDeployName(name string) string { return manifestkind.InfraTypeForName(name) }

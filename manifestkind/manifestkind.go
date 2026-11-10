// Package manifestkind classifies the files a repository declares itself
// with: package manifests (a service exists), deploy manifests (a service
// runs somewhere) and the off-the-shelf images deploy files name. It has no
// dependencies so the resolver and the view engine can share one answer.
package manifestkind

import (
	"path"
	"strings"
)

// A deploy manifest says where and how a service RUNS (fly.toml,
// docker-compose, a Dockerfile, a Kubernetes object); a package manifest
// says that a service EXISTS (package.json, go.mod, a .csproj). A repository
// with three fly.*.toml files beside one package.json has one service with
// three deployments — not four services. The resolver uses these two
// predicates to attach a deploy-declared name to the service it deploys
// instead of minting a twin for every environment.

// IsDeploy reports whether p is a file that declares a deployment
// of a service rather than the service itself.
func IsDeploy(p string) bool {
	p = strings.ToLower(strings.TrimPrefix(p, "./"))
	base := path.Base(p)
	switch {
	case strings.HasPrefix(base, "fly") && strings.HasSuffix(base, ".toml"):
		return true
	case strings.HasPrefix(base, "docker-compose") || strings.HasPrefix(base, "compose."):
		return strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml")
	case base == "dockerfile" || strings.HasPrefix(base, "dockerfile."):
		return true
	case base == "procfile" || base == "render.yaml" || base == "serverless.yml" || base == "serverless.yaml":
		return true
	case strings.HasSuffix(base, ".service"):
		return true
	}
	if strings.HasSuffix(base, ".yml") || strings.HasSuffix(base, ".yaml") {
		for _, seg := range strings.Split(path.Dir(p), "/") {
			switch seg {
			case "k8s", "kubernetes", "deploy", "deployment", "deployments", "charts", "helm", "manifests":
				return true
			}
		}
	}
	return false
}

// IsPackage reports whether p is a file that declares a package or
// application — the file a service node should be anchored to.
func IsPackage(p string) bool {
	base := strings.ToLower(path.Base(strings.TrimPrefix(p, "./")))
	switch base {
	case "package.json", "go.mod", "pyproject.toml", "setup.py", "setup.cfg", "pom.xml",
		"build.gradle", "build.gradle.kts", "cargo.toml", "composer.json", "gemfile", "mix.exs", "pubspec.yaml":
		return true
	}
	return strings.HasSuffix(base, ".csproj") || strings.HasSuffix(base, ".fsproj")
}

// infraImages maps the image or service names deploy files use for
// off-the-shelf infrastructure to the registry's infra node type. A compose
// service "postgres" is a database the application depends on, not an
// application of its own.
var infraImages = map[string]string{
	"postgres": "database", "postgresql": "database", "pg": "database", "mysql": "database", "mariadb": "database",
	"mongo": "database", "mongodb": "database", "elasticsearch": "database", "opensearch": "database",
	"clickhouse": "database", "cockroachdb": "database", "timescaledb": "database", "mssql": "database", "sqlserver": "database",
	"redis": "cache", "memcached": "cache", "valkey": "cache", "keydb": "cache",
	"kafka": "broker", "redpanda": "broker", "rabbitmq": "broker", "nats": "broker", "pulsar": "broker", "activemq": "broker",
	// broker client packages: a file that imports one talks to a broker
	"kafkajs": "broker", "amqplib": "broker", "bullmq": "broker", "@nestjs/microservices": "broker",
	"zookeeper": "infrastructure", "minio": "infrastructure", "nginx": "infrastructure", "traefik": "infrastructure",
	"caddy": "infrastructure", "haproxy": "infrastructure", "mailhog": "infrastructure", "localstack": "infrastructure",
	"centrifugo": "infrastructure", "prometheus": "infrastructure", "grafana": "infrastructure", "jaeger": "infrastructure",
}

// InfraTypeForName returns the infra node type a deploy-declared name
// stands for ("postgres" → database), or "" when the name is an application.
// The name is matched by its last path segment, without tag or version
// ("bitnami/kafka:3.7" → kafka), and "<name>-db"/"<name>-cache" suffixes
// are looked through ("orders-db" → database).
func InfraTypeForName(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	if t, ok := infraImages[n]; ok { // a scoped package name is matched whole
		return t
	}
	if i := strings.LastIndex(n, "/"); i >= 0 {
		n = n[i+1:]
	}
	if i := strings.Index(n, ":"); i >= 0 {
		n = n[:i]
	}
	n = strings.TrimSuffix(strings.TrimSuffix(n, "-server"), "-service")
	if t, ok := infraImages[n]; ok {
		return t
	}
	for _, sep := range []string{"-", "_", "."} {
		for _, suffix := range []string{"db", "database", "cache", "broker", "queue"} {
			if strings.HasSuffix(n, sep+suffix) {
				switch suffix {
				case "db", "database":
					return "database"
				case "cache":
					return "cache"
				default:
					return "broker"
				}
			}
		}
	}
	return ""
}

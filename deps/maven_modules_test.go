package deps

import (
	"testing"
)

const aggPom = `<project>
  <modelVersion>4.0.0</modelVersion>
  <parent>
    <groupId>org.springframework.boot</groupId>
    <artifactId>spring-boot-starter-parent</artifactId>
    <version>4.0.0</version>
  </parent>
  <groupId>com.acme</groupId>
  <artifactId>shop</artifactId>
  <packaging>pom</packaging>
  <modules>
    <module>shop-api</module>
    <module>shop-core</module>
  </modules>
</project>
`

const apiPom = `<project>
  <modelVersion>4.0.0</modelVersion>
  <parent>
    <groupId>com.acme</groupId>
    <artifactId>shop</artifactId>
    <version>1.0</version>
  </parent>
  <artifactId>shop-api</artifactId>
  <dependencies>
    <dependency>
      <groupId>com.acme</groupId>
      <artifactId>shop-core</artifactId>
    </dependency>
    <dependency>
      <groupId>org.springframework.cloud</groupId>
      <artifactId>spring-cloud-starter-config</artifactId>
    </dependency>
  </dependencies>
</project>
`

const corePom = `<project>
  <modelVersion>4.0.0</modelVersion>
  <parent>
    <groupId>com.acme</groupId>
    <artifactId>shop</artifactId>
    <version>1.0</version>
  </parent>
  <artifactId>shop-core</artifactId>
  <dependencies>
    <dependency>
      <groupId>org.springframework.boot</groupId>
      <artifactId>spring-boot-starter-actuator</artifactId>
    </dependency>
  </dependencies>
</project>
`

func mavenModuleReport(t *testing.T) Report {
	t.Helper()
	root := t.TempDir()
	write(t, root, "pom.xml", aggPom)
	write(t, root, "shop-api/pom.xml", apiPom)
	write(t, root, "shop-api/src/main/java/com/acme/api/ApiApplication.java",
		"package com.acme.api;\n\n@SpringBootApplication\npublic class ApiApplication {\n  public static void main(String[] a) { SpringApplication.run(ApiApplication.class, a); }\n}\n")
	write(t, root, "shop-core/pom.xml", corePom)
	write(t, root, "shop-core/src/main/java/com/acme/core/Money.java", "package com.acme.core;\npublic record Money(long cents) {}\n")
	rep, err := Scan(root, []string{"pom.xml", "shop-api/pom.xml", "shop-core/pom.xml"})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// An aggregator with two modules: the module that starts a Spring Boot
// application is an application whatever its starters are called, the library
// module and the aggregator are not.
func TestMavenModules_OnlyApplicationsAreMarked(t *testing.T) {
	rep := mavenModuleReport(t)
	app := map[string]bool{}
	for _, p := range rep.Publishes {
		app[p.File] = p.App
	}
	if len(rep.Publishes) != 3 {
		t.Fatalf("publishes = %+v", rep.Publishes)
	}
	if !app["shop-api/pom.xml"] {
		t.Errorf("shop-api starts a Spring Boot application: want App, got %+v", rep.Publishes)
	}
	if app["shop-core/pom.xml"] || app["pom.xml"] {
		t.Errorf("library module and aggregator must not be applications: %+v", rep.Publishes)
	}
}

// A module's <parent> inside the repository is an internal dependency, with
// the line of the parent's artifactId; an outside parent is not a dependency.
func TestMavenModules_ParentInsideRepoIsInternalDependency(t *testing.T) {
	rep := mavenModuleReport(t)
	var got []Dependency
	for _, d := range rep.Depends {
		if d.Section == "parent" {
			got = append(got, d)
		}
		if d.Name == "org.springframework.boot:spring-boot-starter-parent" {
			t.Errorf("outside parent became a dependency: %+v", d)
		}
	}
	if len(got) != 2 {
		t.Fatalf("parent dependencies = %+v", got)
	}
	for _, d := range got {
		if d.Name != "com.acme:shop" || !d.Internal || d.Ecosystem != "maven" || d.Line != 5 || d.Text != "<artifactId>shop</artifactId>" {
			t.Errorf("parent dependency = %+v", d)
		}
	}
	// The sibling dependency is an ordinary dependency entry.
	found := false
	for _, d := range rep.Depends {
		if d.File == "shop-api/pom.xml" && d.Name == "com.acme:shop-core" {
			found = true
		}
	}
	if !found {
		t.Errorf("sibling dependency missing: %+v", rep.Depends)
	}
}

// A parent that no manifest of the scan publishes is not recorded.
func TestMavenModules_ParentOutsideScanIsNotRecorded(t *testing.T) {
	root := t.TempDir()
	write(t, root, "shop-core/pom.xml", corePom)
	rep, err := Scan(root, []string{"shop-core/pom.xml"})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range rep.Depends {
		if d.Section == "parent" {
			t.Errorf("parent outside the scan recorded: %+v", d)
		}
	}
}

// Spring Boot 4 starter and Spring Cloud server artifacts mark an application
// without any source file.
func TestMavenModules_RenamedStartersAreApplications(t *testing.T) {
	for _, art := range []string{
		"org.springframework.boot:spring-boot-starter-webmvc",
		"org.springframework.cloud:spring-cloud-config-server",
		"org.springframework.cloud:spring-cloud-starter-netflix-eureka-server",
		"org.springframework.cloud:spring-cloud-starter-gateway-server-webflux",
	} {
		root := t.TempDir()
		g, a, _ := cut(art)
		write(t, root, "svc/pom.xml", "<project><groupId>com.acme</groupId><artifactId>svc</artifactId><dependencies><dependency><groupId>"+g+"</groupId><artifactId>"+a+"</artifactId></dependency></dependencies></project>")
		rep, err := Scan(root, []string{"svc/pom.xml"})
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Publishes) != 1 || !rep.Publishes[0].App {
			t.Errorf("%s: want App, got %+v", art, rep.Publishes)
		}
	}
	// presence needs absence: a plain library dependency does not.
	root := t.TempDir()
	write(t, root, "lib/pom.xml", "<project><groupId>com.acme</groupId><artifactId>lib</artifactId><dependencies><dependency><groupId>com.google.guava</groupId><artifactId>guava</artifactId></dependency></dependencies></project>")
	rep, _ := Scan(root, []string{"lib/pom.xml"})
	if len(rep.Publishes) != 1 || rep.Publishes[0].App {
		t.Errorf("library marked as application: %+v", rep.Publishes)
	}
}

func cut(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == ':' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// A library whose documentation names @SpringBootApplication does not start an
// application, and an aggregator (<packaging>pom</packaging>) never is one,
// whatever starter it shares with its modules.
func TestMavenModules_CommentsAndAggregatorsAreNotApplications(t *testing.T) {
	root := t.TempDir()
	write(t, root, "shop-lib/pom.xml", `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.acme</groupId><artifactId>shop-lib</artifactId><version>1</version>
</project>
`)
	write(t, root, "shop-lib/src/main/java/com/acme/lib/EnableShop.java",
		"package com.acme.lib;\n\n/** Add @EnableShop to your @SpringBootApplication class. */\n// SpringApplication.run(Shop.class, args)\npublic @interface EnableShop {}\n")
	write(t, root, "shop-agg/pom.xml", `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.acme</groupId><artifactId>shop-agg</artifactId><version>1</version>
  <packaging>pom</packaging>
  <dependencies>
    <dependency><groupId>org.springframework.boot</groupId><artifactId>spring-boot-starter</artifactId></dependency>
  </dependencies>
</project>
`)
	write(t, root, "shop-app/pom.xml", `<project>
  <modelVersion>4.0.0</modelVersion>
  <groupId>com.acme</groupId><artifactId>shop-app</artifactId><version>1</version>
</project>
`)
	write(t, root, "shop-app/src/main/java/com/acme/app/App.java", "package com.acme.app;\n\n@SpringBootApplication\npublic class App {}\n")
	rep, err := Scan(root, []string{"shop-lib/pom.xml", "shop-agg/pom.xml", "shop-app/pom.xml"})
	if err != nil {
		t.Fatal(err)
	}
	app := map[string]bool{}
	for _, p := range rep.Publishes {
		app[p.File] = p.App
	}
	if len(app) != 3 {
		t.Fatalf("publishes = %+v", rep.Publishes)
	}
	if !app["shop-app/pom.xml"] {
		t.Errorf("a module that starts an application is not marked: %+v", rep.Publishes)
	}
	if app["shop-lib/pom.xml"] {
		t.Errorf("a javadoc mention made a library an application")
	}
	if app["shop-agg/pom.xml"] {
		t.Errorf("an aggregator with a starter dependency is an application")
	}
}

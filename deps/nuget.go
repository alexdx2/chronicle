package deps

import (
	"regexp"
	"strings"
)

type nuget struct{}

var (
	nugetRefRe     = regexp.MustCompile(`(PackageReference|PackageVersion|ProjectReference)\s+Include="([^"]+)"`)
	nugetVersionRe = regexp.MustCompile(`\bVersion="([^"]*)"`)
	nugetIDRe      = regexp.MustCompile(`<PackageId>\s*([^<]*?)\s*</PackageId>`)
	nugetAsmRe     = regexp.MustCompile(`<AssemblyName>\s*([^<]*?)\s*</AssemblyName>`)
	nugetWebRe     = regexp.MustCompile(`(?i)Sdk="Microsoft\.NET\.Sdk\.(?:Web|Worker)|349C5851-65DF-11DA-9384-00065B846F21|<Reference\s+Include="System\.Web(?:\.Http)?[,"]`)
	nugetExeRe     = regexp.MustCompile(`<OutputType>\s*(?:Exe|WinExe)\s*</OutputType>`)
	nugetUnpackRe  = regexp.MustCompile(`<IsPackable>\s*false\s*</IsPackable>`)
	nugetWorkerRe  = regexp.MustCompile(`(?i)Sdk="Microsoft\.NET\.Sdk\.Worker`)
	nugetTestRe    = regexp.MustCompile(`(?i)<IsTestProject>\s*true\s*</IsTestProject>|Include="(?:Microsoft\.NET\.Test\.Sdk|xunit(?:\.core)?|NUnit|MSTest\.TestFramework)"`)
)

func (nuget) matches(p string) bool {
	b := base(p)
	if b == "Directory.Packages.props" || b == "Directory.Build.props" {
		return true
	}
	for _, ext := range []string{".csproj", ".fsproj", ".vbproj"} {
		if strings.HasSuffix(b, ext) {
			return true
		}
	}
	return false
}

func (nuget) parse(_, rel string, body []byte) (Report, error) {
	var r Report
	isProps := strings.HasSuffix(base(rel), ".props")
	var packageID, assembly string
	var idLine, asmLine int
	var idText, asmText string
	unpackable, isApp, isWorker, isTest := false, false, false, false
	for i, line := range strings.Split(string(body), "\n") {
		n := i + 1
		if m := nugetRefRe.FindStringSubmatch(line); m != nil {
			if m[1] == "PackageVersion" {
				// A central version: it completes PackageReference entries
				// elsewhere and is not a dependency of the props file.
				if v := nugetVersionRe.FindStringSubmatch(line); v != nil {
					if r.central == nil {
						r.central = map[string]string{}
					}
					if name := Normalize("nuget", m[2]); r.central[name] == "" {
						r.central[name] = v[1]
					}
				}
				continue
			}
			d := Dependency{Ecosystem: "nuget", File: rel, Line: n, Section: "dependencies", Text: m[0]}
			if m[1] == "ProjectReference" {
				d.Name = Normalize("nuget", strings.ReplaceAll(m[2], `\`, "/"))
				d.Internal = true
			} else {
				d.Name = Normalize("nuget", m[2])
				if v := nugetVersionRe.FindStringSubmatch(line); v != nil {
					d.Version = v[1]
				}
			}
			r.Depends = append(r.Depends, d)
		}
		if m := nugetIDRe.FindStringSubmatch(line); m != nil && packageID == "" {
			packageID, idLine, idText = m[1], n, m[0]
		}
		if m := nugetAsmRe.FindStringSubmatch(line); m != nil && assembly == "" {
			assembly, asmLine, asmText = m[1], n, m[0]
		}
		if nugetWebRe.MatchString(line) || nugetExeRe.MatchString(line) {
			isApp = true
		}
		if nugetWorkerRe.MatchString(line) {
			isWorker = true
		}
		if nugetTestRe.MatchString(line) {
			isTest = true
		}
		if nugetUnpackRe.MatchString(line) {
			unpackable = true
		}
	}
	if isProps || unpackable {
		return r, nil
	}
	name, line, text := packageID, idLine, idText
	if name == "" {
		name, line, text = assembly, asmLine, asmText
	}
	if name == "" {
		name, line = strings.TrimSuffix(base(rel), pathExt(rel)), 1
		text = strings.TrimSpace(strings.TrimPrefix(strings.SplitN(string(body), "\n", 2)[0], "\ufeff"))
	}
	pkg := Package{Name: Normalize("nuget", name), Ecosystem: "nuget", File: rel, Line: line, Text: text, App: isApp, Test: isTest}
	if isWorker {
		pkg.Kind = "worker"
	}
	r.Publishes = append(r.Publishes, pkg)
	return r, nil
}

func pathExt(p string) string {
	b := base(p)
	if i := strings.LastIndex(b, "."); i >= 0 {
		return b[i:]
	}
	return ""
}

// fillCentralNuGetVersions gives PackageReference entries without a Version
// the version centrally managed by a Directory.Packages.props PackageVersion.
func fillCentralNuGetVersions(ds []Dependency, central map[string]string) {
	for i := range ds {
		d := &ds[i]
		if d.Ecosystem == "nuget" && !d.Internal && d.Version == "" {
			d.Version = central[d.Name]
		}
	}
}

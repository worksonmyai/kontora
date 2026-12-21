package pluginwire

import (
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

type ProviderPolicy struct {
	HTTP map[string]HTTPProvider `json:"http,omitempty" yaml:"http,omitempty"`
	Exec map[string]ExecProfile  `json:"exec,omitempty" yaml:"exec,omitempty"`
}

type HTTPProvider struct {
	Origin     string   `json:"origin" yaml:"origin"`
	Methods    []string `json:"methods" yaml:"methods"`
	Credential string   `json:"credential,omitempty" yaml:"credential,omitempty"`
}

type ExecProfile struct {
	Binary string            `json:"binary" yaml:"binary"`
	Args   [][]string        `json:"args" yaml:"args"`
	Env    map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
}

type ProviderHTTPRequest struct {
	Provider string            `json:"provider"`
	Path     string            `json:"path"`
	Method   string            `json:"method"`
	Headers  map[string]string `json:"headers"`
	Body     []byte            `json:"body"`
}

type ProviderExecRequest struct {
	Profile string   `json:"profile"`
	Args    []string `json:"args"`
}

func (p ProviderPolicy) Normalize() (ProviderPolicy, error) {
	var out ProviderPolicy
	if len(p.HTTP) > 0 {
		out.HTTP = maps.Clone(p.HTTP)
	}
	for _, name := range slices.Sorted(maps.Keys(p.HTTP)) {
		h := p.HTTP[name]
		if !ValidLocalID(name) || !ValidPermission("http:"+h.Origin) || len(h.Methods) == 0 || h.Credential != "" && !credentialName.MatchString(h.Credential) {
			return ProviderPolicy{}, fmt.Errorf("providers.http.%s requires an exact origin, methods and a valid optional credential reference", name)
		}
		h.Methods = slices.Clone(h.Methods)
		for _, method := range h.Methods {
			switch method {
			case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS":
			default:
				return ProviderPolicy{}, fmt.Errorf("providers.http.%s: unsupported method %q", name, method)
			}
		}
		slices.Sort(h.Methods)
		h.Methods = slices.Compact(h.Methods)
		out.HTTP[name] = h
	}
	if len(p.Exec) > 0 {
		out.Exec = maps.Clone(p.Exec)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Exec)) {
		e := p.Exec[name]
		if !ValidLocalID(name) || e.Binary == "*" || !ValidPermission("exec:"+e.Binary) || len(e.Args) == 0 {
			return ProviderPolicy{}, fmt.Errorf("providers.exec.%s requires an absolute binary and allowed argument forms", name)
		}
		if len(e.Env) == 0 {
			e.Env = nil
		} else {
			e.Env = maps.Clone(e.Env)
		}
		for key, value := range e.Env {
			if !credentialName.MatchString(key) || strings.ContainsRune(value, 0) {
				return ProviderPolicy{}, fmt.Errorf("providers.exec.%s: invalid environment", name)
			}
		}
		e.Args = slices.Clone(e.Args)
		for i, form := range e.Args {
			if form == nil {
				return ProviderPolicy{}, fmt.Errorf("providers.exec.%s: expected argument list", name)
			}
			e.Args[i] = slices.Clone(form)
			for _, arg := range form {
				if strings.ContainsRune(arg, 0) || strings.ContainsAny(arg, "{}") && arg != "{sha}" && arg != "{repo}" {
					return ProviderPolicy{}, fmt.Errorf("providers.exec.%s: invalid argument form", name)
				}
			}
		}
		slices.SortFunc(e.Args, slices.Compare[[]string])
		e.Args = slices.CompactFunc(e.Args, slices.Equal[[]string])
		out.Exec[name] = e
	}
	return out, nil
}

func (p ProviderPolicy) ValidateRequests(permissions []string) error {
	for _, perm := range permissions {
		kind, name, _ := strings.Cut(perm, ":")
		var ok bool
		switch kind {
		case "provider.http":
			_, ok = p.HTTP[name]
		case "provider.exec":
			_, ok = p.Exec[name]
		default:
			continue
		}
		if !ok {
			return fmt.Errorf("no provider binding for %s", perm)
		}
	}
	for name := range p.HTTP {
		if !slices.Contains(permissions, "provider.http:"+name) {
			return fmt.Errorf("unrequested HTTP provider %q", name)
		}
	}
	for name := range p.Exec {
		if !slices.Contains(permissions, "provider.exec:"+name) {
			return fmt.Errorf("unrequested executable profile %q", name)
		}
	}
	return nil
}

var providerSHA = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
var providerRepo = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*/[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

func (p ExecProfile) Allows(args []string) bool {
	return slices.ContainsFunc(p.Args, func(form []string) bool {
		return slices.EqualFunc(form, args, func(pattern, arg string) bool {
			switch pattern {
			case "{sha}":
				return providerSHA.MatchString(arg)
			case "{repo}":
				return providerRepo.MatchString(arg)
			default:
				return pattern == arg
			}
		})
	})
}

func (p ProviderPolicy) Empty() bool { return len(p.HTTP) == 0 && len(p.Exec) == 0 }

func (p ProviderPolicy) Equal(other ProviderPolicy) bool {
	return reflect.DeepEqual(p, other)
}

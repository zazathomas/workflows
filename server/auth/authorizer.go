package auth

import (
	"context"

	"github.com/argoproj/argo-workflows/v4/server/cache"
	authUtil "github.com/argoproj/argo-workflows/v4/util/auth"
)

func CanI(ctx context.Context, verb, resource, namespace, name string) (bool, error) {
	return CanIWithGroup(ctx, verb, "argoproj.io", resource, namespace, name)
}

// CanIWithGroup checks SelfSubjectAccessReview for any API group, caching
// decisions in the gatekeeper's short-TTL LRU cache when present in ctx.
func CanIWithGroup(ctx context.Context, verb, group, resource, namespace, name string) (bool, error) {
	c, _ := ctx.Value(canICacheContextKey{}).(cache.Interface)
	subj, _ := ctx.Value(canISubjectContextKey{}).(string)
	var key string
	if c != nil && subj != "" {
		key = subj + "\x00" + verb + "\x00" + group + "\x00" + resource + "\x00" + namespace + "\x00" + name
		if v, ok := c.Get(key); ok {
			return v.(bool), nil
		}
	}
	kubeClientset := GetKubeClient(ctx)
	var (
		allowed bool
		err     error
	)
	if group == "argoproj.io" {
		allowed, err = authUtil.CanIArgo(ctx, kubeClientset, verb, resource, namespace, name)
	} else {
		allowed, err = authUtil.CanI(ctx, kubeClientset, []string{verb}, group, namespace, resource)
	}
	if err != nil {
		return false, err
	}
	if c != nil && key != "" {
		c.Add(key, allowed)
	}
	return allowed, nil
}

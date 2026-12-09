package services

import (
	"maps"
	"slices"

	"github.com/nifty-bytes/app-versions-controller/internal/models"
	"go.yaml.in/yaml/v4"
)

// ComponentNames returns every component the app is known to have: those with
// version overrides and those in the blueprint.
func ComponentNames(a *models.App) []string {
	set := map[string]bool{}
	for n := range a.Components {
		set[n] = true
	}
	if comps, ok := a.Blueprint["components"].(map[string]any); ok {
		for n := range comps {
			set[n] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// ComponentTag returns the tag for one component: its own, else the app default.
func ComponentTag(a *models.App, component string) string {
	if c, ok := a.Components[component]; ok && c.Tag != "" {
		return c.Tag
	}
	return a.Tag
}

// RenderValues builds the values.yaml consumed by the app-umbrella chart:
//
//	apps:
//	  <app>:            # effective blueprint, when the app has one
//	    components:
//	      <component>:
//	        tag: <tag>
//	        imageRegistry: <imageRegistry>   # when imageRegistry is set
func RenderValues(apps []*models.App, environment, imageRegistry string) ([]byte, error) {
	out := map[string]any{}
	for _, a := range apps {
		entry := EffectiveBlueprint(a.Name, a.Blueprint, environment)
		if entry == nil {
			entry = map[string]any{}
		}
		comps, _ := entry["components"].(map[string]any)
		if comps == nil {
			comps = map[string]any{}
		}
		names := ComponentNames(a)
		for n := range comps {
			if !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		for _, name := range names {
			tag := ComponentTag(a, name)
			if tag == "" {
				continue
			}
			c, _ := comps[name].(map[string]any)
			if c == nil {
				c = map[string]any{}
			}
			c["tag"] = tag
			if imageRegistry != "" {
				c["imageRegistry"] = imageRegistry
			}
			comps[name] = c
		}
		if len(comps) > 0 {
			entry["components"] = comps
		}
		if len(entry) > 0 {
			out[a.Name] = entry
		}
	}
	return yaml.Marshal(map[string]any{"apps": out})
}

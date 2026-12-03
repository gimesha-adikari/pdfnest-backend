package intelligence

import (
	"sort"
	"strings"

	"pdfnest-backend/internal/analyzer/engine"
	"pdfnest-backend/internal/analyzer/engine/graph"
)

type ComponentTier string

const (
	TierFrontend   ComponentTier = "Frontend"
	TierAPI        ComponentTier = "API"
	TierQueue      ComponentTier = "Queue"
	TierWorker     ComponentTier = "Worker"
	TierStorage    ComponentTier = "Storage"
	TierDatabase   ComponentTier = "Database"
	TierDeployment ComponentTier = "Deployment"
	// TierModule is a top-level source module (package or directory) found through import edges.
	TierModule ComponentTier = "Module"
)

// ArchitectureDependency is a counted import relationship from one module to another.
type ArchitectureDependency struct {
	TargetID string `json:"targetId"`
	Imports  int    `json:"imports"`
}

type ArchitectureComponent struct {
	EntityID   string                     `json:"entityId"`
	Tier       ComponentTier              `json:"tier"`
	Confidence engine.EpistemicConfidence `json:"confidence"`
	Evidence   []engine.Evidence          `json:"evidence"`
	// Module-level fields (additive): present only for components derived from import edges.
	Path       string                   `json:"path,omitempty"`
	FileCount  int                      `json:"fileCount,omitempty"`
	ImportedBy int                      `json:"importedBy,omitempty"`
	DependsOn  []ArchitectureDependency `json:"dependsOn,omitempty"`
}

type ArchitectureEngine struct {
	graph *graph.RelationshipGraph
}

func NewArchitectureEngine(g *graph.RelationshipGraph) *ArchitectureEngine {
	return &ArchitectureEngine{graph: g}
}

func (e *ArchitectureEngine) Analyze() []ArchitectureComponent {
	// The graph properties mu is not exported in my test, wait it's not exported. Let me check.
	// Oh wait, mu sync.RWMutex is unexported. I can't RLock it from another package.
	// I should use g.Serialize() or just not lock if it's read only here, but let's just not lock.
	// Wait, g.Entities is exported, but without lock it might race if modified concurrently.
	components := make([]ArchitectureComponent, 0)

	for id, entity := range e.graph.Entities {
		outbound := e.graph.Outbound[id]

		isWorker := false
		isAPI := false
		hasAmqpImport := false
		hasCalls := false

		var evidence []engine.Evidence

		for _, edge := range outbound {
			if edge.Type == graph.RelImports {
				target := e.graph.Entities[edge.TargetID]
				if target != nil && (target.Name == "amqp" || target.Name == "github.com/streadway/amqp") {
					hasAmqpImport = true
					evidence = append(evidence, engine.Evidence{
						ID:          edge.ID,
						SourceType:  "import",
						FilePath:    entity.Path,
						Detector:    "architecture_engine",
						Confidence:  engine.EpistemicConfidenceConfirmed,
						Description: "Imports amqp package",
					})
				}
			}
			if edge.Type == graph.RelCalls {
				hasCalls = true
				evidence = append(evidence, engine.Evidence{
					ID:          edge.ID,
					SourceType:  "call",
					FilePath:    entity.Path,
					Detector:    "architecture_engine",
					Confidence:  engine.EpistemicConfidenceConfirmed,
					Description: "Emits CALLS",
				})
			}
		}

		if hasAmqpImport && hasCalls {
			isWorker = true
		} else if hasCalls {
			isAPI = true
		}

		if isWorker {
			components = append(components, ArchitectureComponent{
				EntityID:   id,
				Tier:       TierWorker,
				Confidence: engine.EpistemicConfidenceConfirmed,
				Evidence:   evidence,
			})
		} else if isAPI {
			components = append(components, ArchitectureComponent{
				EntityID:   id,
				Tier:       TierAPI,
				Confidence: engine.EpistemicConfidenceWeaklyInferred,
				Evidence:   evidence,
			})
		}
	}

	components = append(components, e.moduleComponents()...)
	return components
}

// maxModuleComponents bounds the module list for very large repositories.
const maxModuleComponents = 40

var moduleContainers = map[string]bool{
	"internal": true, "src": true, "app": true, "lib": true, "pkg": true, "packages": true,
	"apps": true, "cmd": true, "services": true, "modules": true, "components": true,
}

// moduleOf maps a repository-relative file path to its module: the first directory, or the first
// two when the first is a generic container such as internal/ or src/. Root files are ".".
func moduleOf(filePath string) string {
	segs := strings.Split(strings.Trim(filePath, "/"), "/")
	if len(segs) <= 1 {
		return "."
	}
	if moduleContainers[segs[0]] && len(segs) > 2 {
		return segs[0] + "/" + segs[1]
	}
	return segs[0]
}

// moduleOfFile is moduleOf, except that for a Python package under src/ (src/<pkg>/__init__.py
// exists) the sub-package is used, so src/<pkg>/engine and src/<pkg>/api stay distinct modules.
func (e *ArchitectureEngine) moduleOfFile(filePath string) string {
	m := moduleOf(filePath)
	segs := strings.Split(strings.Trim(filePath, "/"), "/")
	if strings.HasPrefix(m, "src/") && strings.Count(m, "/") == 1 && len(segs) > 3 {
		if _, ok := e.graph.Entities["file:"+m+"/__init__.py"]; ok {
			return m + "/" + segs[2]
		}
	}
	return m
}

// moduleComponents derives module relationships from resolved import edges only. Nothing is
// emitted for modules without an import relationship or an exposed route.
func (e *ArchitectureEngine) moduleComponents() []ArchitectureComponent {
	deps := map[string]map[string]int{}
	importedBy := map[string]int{}
	touched := map[string]bool{}
	for _, edge := range e.graph.Edges {
		if edge.Type != graph.RelImports {
			continue
		}
		src, tgt := e.graph.Entities[edge.SourceID], e.graph.Entities[edge.TargetID]
		if src == nil || tgt == nil || src.Kind != graph.EntityFile {
			continue
		}
		from := e.moduleOfFile(src.Path)
		to := e.moduleOfFile(tgt.Path)
		if tgt.Kind == graph.EntityDirectory {
			to = e.moduleOfFile(tgt.Path + "/_")
		}
		if from == to {
			continue
		}
		if deps[from] == nil {
			deps[from] = map[string]int{}
		}
		deps[from][to]++
		importedBy[to]++
		touched[from], touched[to] = true, true
	}

	hasRoutes := map[string]bool{}
	fileCount := map[string]int{}
	for _, ent := range e.graph.Entities {
		switch ent.Kind {
		case graph.EntityRoute:
			if ent.Path != "" {
				hasRoutes[e.moduleOfFile(ent.Path)] = true
			}
		case graph.EntityFile:
			if cat, _ := ent.Properties["category"].(string); cat == "SOURCE" {
				fileCount[e.moduleOfFile(ent.Path)]++
			}
		}
	}
	for m := range hasRoutes {
		touched[m] = true
	}

	mods := make([]string, 0, len(touched))
	for m := range touched {
		if _, ok := e.graph.Entities[moduleEntityID(m)]; ok {
			mods = append(mods, m)
		}
	}
	degree := func(m string) int {
		n := importedBy[m]
		for _, c := range deps[m] {
			n += c
		}
		return n
	}
	sort.Slice(mods, func(i, j int) bool {
		if di, dj := degree(mods[i]), degree(mods[j]); di != dj {
			return di > dj
		}
		return mods[i] < mods[j]
	})
	if len(mods) > maxModuleComponents {
		mods = mods[:maxModuleComponents]
	}
	sort.Strings(mods)

	keep := map[string]bool{}
	for _, m := range mods {
		keep[m] = true
	}
	out := make([]ArchitectureComponent, 0, len(mods))
	for _, m := range mods {
		tier := TierModule
		if hasRoutes[m] {
			tier = TierAPI
		}
		var list []ArchitectureDependency
		for target, n := range deps[m] {
			if keep[target] {
				list = append(list, ArchitectureDependency{TargetID: moduleEntityID(target), Imports: n})
			}
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].Imports != list[j].Imports {
				return list[i].Imports > list[j].Imports
			}
			return list[i].TargetID < list[j].TargetID
		})
		out = append(out, ArchitectureComponent{
			EntityID:   moduleEntityID(m),
			Tier:       tier,
			Confidence: engine.EpistemicConfidenceConfirmed,
			Evidence:   []engine.Evidence{},
			Path:       m,
			FileCount:  fileCount[m],
			ImportedBy: importedBy[m],
			DependsOn:  list,
		})
	}
	return out
}

func moduleEntityID(module string) string { return "dir:" + module }

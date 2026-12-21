package agent

import "github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"

// RuntimeCatalog projects the current choices in the reviewed model registry.
func RuntimeCatalog() []RuntimeExecutor {
	entries := models.All()
	defaults := models.Holders(models.ExecutorDefault)
	catalog := make([]RuntimeExecutor, 0, len(defaults))
	for _, family := range defaults {
		executor := Executor(family.Executor)
		option := RuntimeExecutor{Executor: executor, DefaultModel: family.ID}
		for _, entry := range entries {
			if entry.Executor == string(executor) && entry.State == models.StateCurrent {
				option.Models = append(option.Models, RuntimeModel{
					ID: entry.ID, Label: entry.Labels[0], Efforts: entry.Efforts,
					DefaultEffort: entry.DefaultEffort, MaxEffort: entry.MaxEffort,
					Frontier: entry.HasRole(models.Frontier),
				})
			}
		}
		catalog = append(catalog, option)
	}
	return catalog
}

// RuntimeCatalogForRead includes a retired model explicitly named by a frozen runtime.
func RuntimeCatalogForRead(executor Executor, model string) []RuntimeExecutor {
	catalog := RuntimeCatalog()
	entry, ok := models.Known(model)
	if !ok || entry.Executor != string(executor) || entry.State != models.StateRetired {
		return catalog
	}
	for i := range catalog {
		if catalog[i].Executor == executor {
			catalog[i].Models = append(catalog[i].Models, RuntimeModel{
				ID: entry.ID, Label: entry.Labels[0], Efforts: entry.EffortLevels(),
				DefaultEffort: entry.DefaultEffort, MaxEffort: entry.MaxEffort,
				Frontier: entry.HasRole(models.Frontier),
			})
		}
	}
	return catalog
}

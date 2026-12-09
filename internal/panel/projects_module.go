package panel

// The Projects screens (list, create, delete, jobs). They are not a rail
// module: with no project selected the shell shows only the top bar.
// Owner prefix: projects_*.

func init() {
	RegisterScript("projects.css")
	RegisterRoutes(func(r *Router) {
		p := r.P
		r.Page("GET /projects", p.projectsPage)
		r.Page("GET /projects/_new", p.newProjectDialog)
		r.Page("GET /projects/_stats", p.projectsStats)
		r.Page("GET /projects/_usage", p.projectsUsage)
		r.Page("POST /projects", p.createProject)
		r.Page("GET /jobs/{kind}/{ref}", p.jobStatus)
		r.Page("POST /jobs/dismiss/{ref}", p.dismissJob)
		r.Proj("POST /projects/{ref}/restart", p.restartProject)
		r.Proj("GET /projects/{ref}/_delete", p.deleteDialog)
		r.Proj("POST /projects/{ref}/delete", p.deleteProject)
	})
}

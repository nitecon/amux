package hud

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/widget"
	gatewayclient "github.com/nitecon/amux/gateway/client"
	projectid "github.com/nitecon/amux/identity/project"
)

func (b *Browser) repositorySettings() fyne.CanvasObject {
	b.repositoryProject = widget.NewLabel("")
	b.repositoryEntry = widget.NewEntry()
	b.repositoryEntry.SetPlaceHolder("https://github.com/owner/repository.git")
	b.repositoryStatus = widget.NewLabel("")
	b.repositoryStatus.Wrapping = fyne.TextWrapWord
	b.repositorySave = widget.NewButton("Save repository mapping", func() {
		project := b.repositorySelection
		remote := strings.TrimSpace(b.repositoryEntry.Text)
		if _, err := projectid.ParseRemote(remote); err != nil {
			b.repositoryStatus.SetText("Enter a valid Git repository URL (SSH or HTTPS).")
			return
		}
		b.repositorySave.Disable()
		b.repositoryStatus.SetText("Saving repository mapping…")
		if !b.launchWithTimeout(0, func(ctx context.Context) {
			mapped, err := b.client.UpdateRepository(ctx, project, remote)
			b.dispatch(func() {
				if ctx.Err() != nil {
					return
				}
				if err == nil {
					for i := range b.projectItems {
						if b.projectItems[i].Ident == project {
							b.projectItems[i].Project = *mapped
						}
					}
					b.applyProjectFilter()
				}
				if b.repositorySelection != project {
					return
				}
				b.repositorySave.Enable()
				if err != nil {
					var response *gatewayclient.HTTPError
					if errors.As(err, &response) && response.Status == http.StatusConflict {
						b.repositoryStatus.SetText("Repository mapping could not be saved. Check whether another project already uses this repository.")
						return
					}
					b.repositoryStatus.SetText("Save repository mapping: " + err.Error())
					return
				}
				b.repositoryStatus.SetText("Repository mapping saved. You can now check out this project.")
			})
		}) {
			b.repositorySave.Enable()
		}
	})
	b.refreshRepositorySettings()
	help := widget.NewLabel("Map the selected gateway project to its Git repository. This setting is shared by all machines.")
	help.Wrapping = fyne.TextWrapWord
	return container.NewVBox(widget.NewSeparator(), widget.NewLabel("Repository mapping"),
		b.repositoryProject, help, b.repositoryEntry, b.repositorySave, b.repositoryStatus)
}

func (b *Browser) refreshRepositorySettings() {
	if b.repositoryEntry == nil {
		return
	}
	project, remote := "", ""
	for _, item := range b.projectItems {
		if item.Ident == b.selectedProject && b.localRailSelection == "" {
			project = item.Ident
			if item.CanonicalRemote != nil {
				remote = *item.CanonicalRemote
			}
			break
		}
	}
	if project != b.repositorySelection {
		b.repositorySelection = project
		b.repositoryEntry.SetText(remote)
		b.repositoryStatus.SetText("")
	}
	if project == "" {
		b.repositoryProject.SetText("Select a gateway project to configure its repository.")
		b.repositoryEntry.Disable()
		b.repositorySave.Disable()
	} else {
		b.repositoryProject.SetText("Project: " + project)
		b.repositoryEntry.Enable()
		b.repositorySave.Enable()
	}
}

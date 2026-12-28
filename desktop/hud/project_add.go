package hud

import (
	"context"
	"fmt"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/nitecon/amux/client/control"
	projectid "github.com/nitecon/amux/identity/project"
)

// openAddProject shows the wizard that clones or opens a repository on this
// machine and registers it with the gateway.
func (b *Browser) openAddProject() {
	previous := b.selection.MainView
	if previous == "" {
		previous = "Tasks"
	}
	back := widget.NewButtonWithIcon("Back", theme.NavigateBackIcon(), func() { b.setMainView(previous) })
	parent := b.projectsDirectory()
	source := widget.NewEntry()
	source.SetPlaceHolder("Git repository URL")
	status := widget.NewLabel("")
	status.Wrapping = fyne.TextWrapWord
	progress := widget.NewProgressBarInfinite()
	progress.Hide()
	progress.Stop()
	var options []*widget.Button
	setBusy := func(busy bool) {
		for _, button := range options {
			if busy {
				button.Disable()
			} else {
				button.Enable()
			}
		}
		if busy {
			source.Disable()
			return
		}
		source.Enable()
		if parent == "" {
			options[1].Disable()
		}
		progress.Stop()
		progress.Hide()
	}
	start := func(method string) {
		repository := strings.TrimSpace(source.Text)
		var destination string
		if method == cloneInProjects {
			var err error
			if destination, err = projectid.CloneDestination(parent, repository); err != nil {
				status.SetText(err.Error())
				return
			}
		} else if method == cloneAtLocation && repository == "" {
			status.SetText("Enter the repository URL to clone.")
			return
		}
		setBusy(true)
		showProgress := func(folder string) {
			if method == openInFolder {
				status.SetText("Registering checkout at " + folder)
			} else {
				status.SetText("Cloning into " + folder)
			}
			progress.Show()
			progress.Start()
		}
		status.SetText("")
		if destination != "" {
			showProgress(destination)
		}
		if !b.launchWithTimeout(0, func(ctx context.Context) {
			if method != cloneInProjects {
				title := "Choose the existing checkout"
				if method == cloneAtLocation {
					title = "Choose an empty folder for the clone"
				}
				var err error
				destination, err = pickCheckoutFolder(ctx, title, parent)
				if err != nil || destination == "" {
					b.dispatch(func() {
						if ctx.Err() == nil {
							setBusy(false)
							if err != nil {
								status.SetText(err.Error())
							}
						}
					})
					return
				}
				b.dispatch(func() {
					if ctx.Err() == nil {
						showProgress(destination)
					}
				})
			}
			checkout, err := b.addProject(ctx, method, parent, destination, repository)
			b.dispatch(func() {
				if ctx.Err() != nil {
					return
				}
				setBusy(false)
				if err != nil {
					status.SetText(err.Error())
					return
				}
				status.SetText("Added " + checkout.GatewayProject + " at " + checkout.Directory)
				b.Refresh()
			})
		}) {
			setBusy(false)
			status.SetText("The desktop is closing.")
		}
	}
	choices := container.New(layout.NewCustomPaddedVBoxLayout(8))
	for _, option := range []struct{ method, label, description string }{
		{openInFolder, "Add Existing Checkout", "Use a repository that is already on this machine."},
		{cloneInProjects, cloneInProjects, parent},
		{cloneAtLocation, cloneAtLocation, "Choose the folder where Git should put the repository."},
	} {
		description := option.description
		if description == "" {
			description = "Set the projects directory in Settings → Workspace."
		}
		button := widget.NewButtonWithIcon(option.label, theme.FolderOpenIcon(), func() { start(option.method) })
		button.Alignment = widget.ButtonAlignLeading
		options = append(options, button)
		choices.Add(settingsCard(container.NewVBox(button, widget.NewLabel(description))))
	}
	setBusy(false)
	form := container.New(layout.NewCustomPaddedVBoxLayout(10),
		widget.NewLabel("Repository URL for cloning"), source, choices,
		status, progress, container.NewHBox(back, layout.NewSpacer()))
	controls := toolbarTheme{Theme: fyne.CurrentApp().Settings().Theme()}
	b.checkoutPage.Objects = []fyne.CanvasObject{browserPanel(settingsPage("Add project", container.NewThemeOverride(form, controls)))}
	b.checkoutPage.Refresh()
	b.setMainView("Checkout")
}

// addProject clones the repository when the method asks for it and registers
// the resulting checkout with the gateway.
func (b *Browser) addProject(ctx context.Context, method, parent, destination, repository string) (projectid.Identity, error) {
	var err error
	switch method {
	case cloneInProjects:
		destination, err = projectid.CloneRepository(ctx, parent, repository)
	case cloneAtLocation:
		destination, err = projectid.CloneRepositoryAt(ctx, destination, repository)
	}
	if err != nil {
		return projectid.Identity{}, err
	}
	return b.registerCheckout(ctx, destination)
}

func (b *Browser) registerCheckout(ctx context.Context, directory string) (projectid.Identity, error) {
	checkout, err := projectid.ResolveCheckout(ctx, directory)
	if err != nil {
		return checkout, err
	}
	if checkout.GatewayProject == "" {
		return checkout, fmt.Errorf("the checkout needs a Git origin before it can be registered")
	}
	if b.clientConfigPath == "" {
		return checkout, b.client.RegisterRepository(ctx, checkout.GatewayProject, checkout.Upstream, true)
	}
	return checkout, b.updateClientCheckout(ctx, control.CheckoutChange{Project: checkout.GatewayProject, Checkout: checkout.Directory, Recreate: true})
}

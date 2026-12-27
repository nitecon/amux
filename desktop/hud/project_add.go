package hud

import (
	"context"
	"fmt"
	"github.com/nitecon/amux/client/control"
	projectid "github.com/nitecon/amux/identity/project"
)

// openAddProject shows the wizard that clones or opens a repository on this
// machine and registers it with the gateway.
func (b *Browser) openAddProject() {
	parent := b.projectsDirectory()
	b.openCheckoutWizard(parent, checkoutWizard{
		title: "Add project", existingDirectory: parent,
		existingLabel: "Add Existing Checkout", existingProgress: "Registering checkout at ",
	}, func() (checkoutOperation, string) {
		return func(ctx context.Context, method, parent, destination, repository string) (func(bool) string, error) {
			checkout, err := b.addProject(ctx, method, parent, destination, repository)
			if err != nil {
				return nil, err
			}
			return func(bool) string {
				b.Refresh()
				return "Added " + checkout.GatewayProject + " at " + checkout.Directory
			}, nil
		}, ""
	})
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

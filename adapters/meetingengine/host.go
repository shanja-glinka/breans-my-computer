package meetingengine

import (
	"context"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

// Check starts the headless browser and the recognition program for a moment. A computer that cannot run them answers a
// *[HostError].
func (t Toolset) Check(ctx context.Context) error {
	browser, err := t.Browser()
	if err != nil {
		return err
	}
	if err := webpage.CheckLibraries(ctx, webpage.Libraries(browser)...); err != nil {
		return err
	}
	if err := webpage.CheckBrowser(ctx, browser, webpage.Options{Binding: bindingName, Script: pageScript("{}")}); err != nil {
		return err
	}
	return t.Toolset.Check(ctx)
}

// Check starts the full browser without a window for a moment, as [Toolset.Check] does.
func (t SignInTools) Check(ctx context.Context) error {
	browser, err := t.Browser()
	if err != nil {
		return err
	}
	if err := webpage.CheckLibraries(ctx, webpage.Libraries(browser)...); err != nil {
		return err
	}
	return webpage.CheckBrowser(ctx, browser, webpage.Options{Binding: bindingName, Script: pageScript("{}"), Args: []string{"--headless=new"}})
}

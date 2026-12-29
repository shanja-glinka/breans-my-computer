package variables

import (
	"errors"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

type demandList []ws1.Variable

func (d demandList) List() ([]ws1.Variable, error) {
	if d == nil {
		return nil, errors.New("unavailable")
	}
	return d, nil
}

func TestDemandDoesNotRequireOrInventAFolder(t *testing.T) {
	t.Parallel()
	d := demandList{{Name: "UNRELATED"}, {Name: clisupport.DemandKey}}
	if got, err := DemandNames(d); err != nil || !slices.Equal(got, []string{clisupport.DemandKey}) {
		t.Fatal(got, err)
	}
	d = append(d, ws1.Variable{Name: clisupport.DemandFolder})
	if got, err := DemandNames(d); err != nil || !clisupport.DemandVariables(got) {
		t.Fatal(got, err)
	}
	for _, list := range []demandList{nil, d[:1], d[2:]} {
		if _, err := DemandNames(list); err == nil {
			t.Fatal("selection without a key")
		}
	}
}

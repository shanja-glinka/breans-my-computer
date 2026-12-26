package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolexec"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/webpage"
)

func TestDeskFileChangeRequiresOwnerPermissionAndExactRead(t *testing.T) {
	r := newDeskRig(t)
	path := r.put("Прайсы/Прайс.csv", "Товар;Цена\nНасос;100\n")
	folder := filepath.Dir(path)
	change := `{"files":[{"folder":"Прайсы","path":"Прайс.csv","scale":{"range":"B2","by":"1.10","to":"1"}}]}`
	r.no("только человек", "file", "write", "Прайсы")
	delete(r.env, roletoolexec.EnvFolderMode)
	delete(r.env, roletoolexec.EnvPersonal)
	r.ok("только чтение", "file", "allow", folder)
	r.ok("может менять и создавать", "file", "write", "Прайсы")
	r.no("просьбе владельца", "file", "change", change)
	r.env[roletoolexec.EnvFolderMode] = "read"
	r.env[roletoolexec.EnvPersonal] = "trusted-request"
	r.env[roletoolexec.EnvOwnerWords] = "Подними цену в прайсе"
	r.no("Сначала прочитай", "file", "change", change)
	r.ok("Насос", "file", "read", "Прайсы", "Прайс.csv")
	r.ok("Карточка с разницей", "file", "change", change)
	if data, err := os.ReadFile(path); err != nil || string(data) != "Товар;Цена\nНасос;110\n" {
		t.Fatalf("prices=%q err=%v", data, err)
	}
	delete(r.env, roletoolexec.EnvPersonal)
	delete(r.env, roletoolexec.EnvFolderMode)
	r.ok("только для чтения", "file", "readonly", "Прайсы")
}

func TestDeskFileChangeUsesOnlyItsWorkspaceAndTracksPages(t *testing.T) {
	r := newDeskRig(t)
	path := r.put("Прайсы/Прайс.csv", "Товар;Цена\nНасос;100\n")
	spec := r.put("assistant/patch.json", `{"files":[{"folder":"Прайсы","path":"Прайс.csv","cells":{"B2":"120"}}]}`)
	r.put("not-workspace/leak.txt", "secret")
	if err := os.Symlink(filepath.Join(r.home, "not-workspace", "leak.txt"), filepath.Join(filepath.Dir(spec), "leak.txt")); err != nil {
		t.Fatal(err)
	}
	r.picked = filepath.Dir(path)
	r.ok("разрешил папку", "file", "ask")
	r.env[roletoolexec.EnvWorkFolder] = filepath.Dir(spec)
	r.env[roletoolexec.EnvOwnerWords] = "Подними цену в прайсе"
	r.page = webpage.Result{Text: "цена 10", FinalURL: "https://shop.example/"}
	r.ok("цена 10", "page", "read", "https://shop.example")
	r.ok("Насос", "file", "read", "Прайсы", "Прайс.csv")
	r.no("уже прочитан файл", "page", "read", "https://shop.example")
	r.ok("Ничего не изменено", "file", "change", "patch.json")
	r.no("относительный путь", "file", "change", spec)
	r.no("неизвестных и повторяющихся", "file", "change", `{"files":[],"files":[]}`)
	r.no("за пределы", "file", "change", `{"files":[{"folder":"Прайсы","path":"копия.txt","from":"leak.txt"}]}`)
	if data, err := os.ReadFile(path); err != nil || string(data) != "Товар;Цена\nНасос;100\n" {
		t.Fatalf("prices=%q err=%v", data, err)
	}
}

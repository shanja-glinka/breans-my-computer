package videoengine

import (
	"embed"
	"io/fs"
	"path"
	"sort"
)

//go:embed kits
var kits embed.FS

// Kit is a starting project a role copies into its folder and changes: a scene, its data, a narration and a mix plan.
type Kit struct {
	Name  string
	About string
}

// Kits lists the kits.
func Kits() []Kit {
	return []Kit{
		{"office-satire", "сатирический «учебный фильм» 4:3 в стиле ретро-мультфильма: герой, офис, клавиатура, кружка; ролик Breans «Modern Office Practice» v4 целиком"},
		{"explainer", "объясняющий ролик 16:9: заголовок, шаги с номерами, растущая схема, финальная карточка; слова — в content.json"},
		{"vertical-short", "вертикальный short 9:16 для Reels, Shorts и TikTok: зацепка за 2 секунды, слова по одному, прогресс, призыв; безопасные зоны соблюдены"},
		{"kinetic", "кинетическая типографика 16:9: фразы падают, выезжают, печатаются и складываются в такт голосу; манифест, тизер, цитата"},
	}
}

// KitFiles returns the files of a kit by their names inside it, or false for an unknown kit.
func KitFiles(name string) (map[string][]byte, bool) {
	found := false
	for _, k := range Kits() {
		found = found || k.Name == name
	}
	if !found {
		return nil, false
	}
	out := map[string][]byte{}
	root := path.Join("kits", name)
	_ = fs.WalkDir(kits, root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := kits.ReadFile(p)
		if err == nil {
			rel := p[len(root)+1:]
			out[rel] = b
		}
		return err
	})
	return out, len(out) > 0
}

// SortedNames returns the names of files in order.
func SortedNames(files map[string][]byte) []string {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

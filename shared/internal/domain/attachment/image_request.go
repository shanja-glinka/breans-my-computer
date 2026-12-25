package attachment

import (
	"strings"
	"unicode"
)

// IsImageRequest identifies a message that needs a turn with file output.
// Classification alone never grants access to a provider.
func IsImageRequest(message string) bool {
	return ImageRequestPrompt(message) != ""
}

// ImageRequestPrompt returns the exact explicit request, without any leading mentions.
func ImageRequestPrompt(message string) string {
	prompt := imagePrompt(message)
	if MatchesImageRequest(message, prompt) {
		return prompt
	}
	return ""
}

func imagePrompt(message string) string {
	request := strings.TrimSpace(message)
	for strings.HasPrefix(request, "@") {
		end := strings.IndexFunc(request, unicode.IsSpace)
		if end < 2 {
			return ""
		}
		request = strings.TrimSpace(request[end:])
	}
	return request
}

// MatchesImageRequest requires the original person's complete request and an opening image command.
// The explicit /image command works independently of the prompt's language. A leading chat mention
// may address the agent and is excluded from the text sent to the image provider.
func MatchesImageRequest(message, prompt string) bool {
	request := imagePrompt(message)
	if request == "" || request != prompt {
		return false
	}
	lower := strings.ToLower(request)
	// Courtesy words are part of the verbatim prompt. Ignore them only for classifying the intent.
	for range 2 {
		for _, prefix := range []string{"пожалуйста", "будь добр", "будь добра", "please", "можешь", "можете", "сможешь", "можно", "can you", "could you", "would you"} {
			if rest, ok := strings.CutPrefix(lower, prefix); ok && startsWithRequestSeparator(rest) {
				lower = strings.TrimLeftFunc(rest, requestSeparator)
				break
			}
		}
	}
	// "Generate" by itself is ambiguous. A request for text, code or other
	// output must never authorize an image provider call.
	for _, verb := range []string{"generate", "сгенерируй", "сгенерируйте", "сгенерировать"} {
		if rest, ok := strings.CutPrefix(lower, verb); ok && startsWithRequestSeparator(rest) {
			return visualObject(rest)
		}
	}
	// English phrasal verbs can request writing or reasoning instead of an image.
	if words := strings.FieldsFunc(lower, requestSeparator); len(words) >= 2 {
		switch words[0] + " " + words[1] {
		case "draw up", "draw on", "draw from", "draw conclusions", "sketch out":
			return false
		}
	}
	for _, prefix := range []string{
		"/image", "draw", "illustrate", "paint", "create an image", "make an image",
		"make a picture", "create a picture", "sketch", "make me an image",
		"нарисуй", "нарисуйте", "создай изображение", "создайте изображение",
		"нарисовать", "изобрази", "изобразить", "создай картинку", "создать картинку",
		"сделай картинку", "сделай мне картинку", "сделать картинку", "сделай изображение", "сделай иллюстрацию", "создай иллюстрацию",
		"dessine", "dessinez", "génère une image", "dibuja", "dibuje", "genera una imagen",
		"desenha", "desenhe", "gere uma imagem", "zeichne", "zeichnen sie", "erstelle ein bild",
		"disegna", "genera un'immagine", "teken", "genereer een afbeelding", "narysuj", "wygeneruj obraz",
		"ارسم", "צייר", "चित्र बनाओ", "resim çiz",
	} {
		rest, ok := strings.CutPrefix(lower, prefix)
		if ok && startsWithRequestSeparator(rest) && strings.TrimLeftFunc(rest, requestSeparator) != "" {
			return true
		}
	}
	for _, prefix := range []string{"请画", "帮我画", "画一张", "生成一张", "請畫", "畫一張", "画像を生成", "絵を描いて", "그려", "그림을 그려"} {
		if rest, ok := strings.CutPrefix(lower, prefix); ok && strings.TrimSpace(rest) != "" {
			return true
		}
	}
	return false
}

func visualObject(rest string) bool {
	for word := range strings.FieldsFuncSeq(rest, func(r rune) bool { return !unicode.IsLetter(r) }) {
		switch word {
		case "a", "an", "the", "me", "please", "of", "for", "мне", "нам", "пожалуйста", "для", "меня", "нас":
			continue
		case "image", "picture", "photo", "drawing", "logo", "illustration", "poster", "portrait", "icon", "art", "avatar", "sketch",
			"изображение", "изображения", "картинку", "картинки", "фото", "фотографию", "рисунок", "аватар", "аватарку", "логотип", "портрет", "плакат", "постер", "иллюстрацию", "обложку", "иконку", "арт", "эскиз", "баннер", "пейзаж", "открытку", "стикер",
			"кота", "котика", "котёнка", "котенка", "кошку", "собаку", "щенка", "котиков", "котят", "cat", "kitten", "dog", "puppy":
			return true
		default:
			return false
		}
	}
	return false
}

func startsWithRequestSeparator(rest string) bool {
	for _, r := range rest {
		return requestSeparator(r)
	}
	return false
}

func requestSeparator(r rune) bool { return unicode.IsSpace(r) || r == ':' || r == ',' }

package speechengine

import (
	"errors"

	"github.com/shanja-glinka/breans-speech/client"
)

// Failure identifies a safe local diagnostic. Service messages, paths and audio never cross this boundary.
type Failure string

// Problem maps a failed local operation to a stable service code.
func Problem(err error) Failure {
	if failure, ok := errors.AsType[Failure](err); ok {
		return failure
	}
	if p, ok := errors.AsType[*client.Error](err); ok {
		return Failure(p.Code)
	}
	return "service_unavailable"
}

// Error names the cause and the next step for the owner.
func (f Failure) Error() string {
	switch f {
	case "preparing":
		return "распознавание речи ещё готовится. Повтори через минуту"
	case "audio_unreadable":
		return "не удалось прочитать запись. Проверь файл или преобразуй его в WAV"
	case "too_long":
		return "диктовка длиннее допустимого времени. Раздели её на части и повтори"
	case "decoder_missing":
		return "для этого формата нужен ffmpeg. Установи инструменты командой workcore meeting setup или передай WAV"
	case "file_not_found", "path_not_allowed":
		return "запись недоступна. Проверь путь и разрешение на чтение"
	case "language_unsupported":
		return "для этого языка нет подходящей модели. Проверь язык интерфейса и обнови программу"
	case "model_not_installed", "model_unknown":
		return "модель или движок речи не установлены. Обнови программу или попроси администратора установить комплект речи"
	case "policy_denied":
		return "на этом компьютере ограничено распознавание речи. Попроси администратора проверить разрешённые движки"
	case "setting_invalid", "request_invalid":
		return "параметры распознавания не поддерживаются. Обнови и перезапусти программу"
	case "model_invalid", "pack_corrupt":
		return "файлы распознавания повреждены. Переустанови комплект речи"
	case "download_failed":
		return "не удалось скачать комплект речи. Проверь сеть и свободное место и повтори"
	case "disk_full":
		return "не хватает места для распознавания. Освободи место на диске и повтори"
	case "queue_full":
		return "очередь записей заполнена. Повтори через минуту"
	case "memory_limit":
		return "распознавание превысило лимит памяти. Попроси администратора проверить лимит или установить более лёгкую модель"
	case "engine_failed":
		return "движок речи остановился. Повтори распознавание и при повторном сбое перезапусти программу"
	case "job_not_found", "cancelled":
		return "распознавание отменено или результат уже удалён. Запусти его заново"
	case "home_unsafe":
		return "папка распознавания открыта другим пользователям или принадлежит другому владельцу. Проверь владельца и установи права 0700"
	case "version_conflict":
		return "версии программы и службы речи различаются. Перезапусти «Мой компьютер»"
	default:
		return "местная служба речи недоступна. Запусти или обнови «Мой компьютер» и повтори"
	}
}

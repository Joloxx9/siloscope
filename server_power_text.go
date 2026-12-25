package main

import "fmt"

// viewerTexts is what players show before Silo restarts or shuts down, in the
// interface language of whoever started it.
type viewerTexts struct {
	restartTitle, shutdownTitle         string
	restart, shutdown                   string // %s: when
	inSeconds, inMinute, inMinutes      string
	restartCancelled, shutdownCancelled string
}

var viewerTextsByLanguage = map[string]viewerTexts{
	"en": {"Server restart", "Server shutdown",
		"The server will restart %s. Playback will be back shortly.", "The server will shut down %s.",
		"in %d seconds", "in a minute", "in %d min",
		"The server restart was cancelled.", "The server shutdown was cancelled."},
	"de": {"Server-Neustart", "Server-Abschaltung",
		"Der Server wird %s neu gestartet. Die Wiedergabe ist gleich wieder da.", "Der Server wird %s heruntergefahren.",
		"in %d Sekunden", "in einer Minute", "in %d Min.",
		"Der Server-Neustart wurde abgebrochen.", "Die Server-Abschaltung wurde abgebrochen."},
	"es": {"Reinicio del servidor", "Apagado del servidor",
		"El servidor se reiniciará %s. La reproducción volverá enseguida.", "El servidor se apagará %s.",
		"en %d segundos", "en un minuto", "en %d min",
		"El reinicio del servidor se ha cancelado.", "El apagado del servidor se ha cancelado."},
	"fr": {"Redémarrage du serveur", "Arrêt du serveur",
		"Le serveur va redémarrer %s. La lecture reviendra dans un instant.", "Le serveur va s’arrêter %s.",
		"dans %d secondes", "dans une minute", "dans %d min",
		"Le redémarrage du serveur a été annulé.", "L’arrêt du serveur a été annulé."},
	"pl": {"Restart serwera", "Wyłączenie serwera",
		"Serwer zostanie uruchomiony ponownie %s. Odtwarzanie wróci po chwili.", "Serwer zostanie wyłączony %s.",
		"za %d sekund", "za minutę", "za %d min",
		"Restart serwera został anulowany.", "Wyłączenie serwera zostało anulowane."},
}

func viewerTextsFor(language string) viewerTexts {
	if texts, ok := viewerTextsByLanguage[language]; ok {
		return texts
	}
	return viewerTextsByLanguage["en"]
}

func (texts viewerTexts) title(action string) string {
	if action == "shutdown" {
		return texts.shutdownTitle
	}
	return texts.restartTitle
}

func (texts viewerTexts) cancelled(action string) string {
	if action == "shutdown" {
		return texts.shutdownCancelled
	}
	return texts.restartCancelled
}

func (texts viewerTexts) notice(action string, seconds int) string {
	when := fmt.Sprintf(texts.inSeconds, seconds)
	if seconds == 60 {
		when = texts.inMinute
	} else if seconds > 60 && seconds%60 == 0 {
		when = fmt.Sprintf(texts.inMinutes, seconds/60)
	}
	if action == "shutdown" {
		return fmt.Sprintf(texts.shutdown, when)
	}
	return fmt.Sprintf(texts.restart, when)
}

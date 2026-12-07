# CrossPointer 2026.12.4 - Guido Cauli <guido.cauli@gmail.com>

Condivide un solo mouse tra più computer in rete, su sistemi operativi diversi,
come se i loro schermi fossero un unico desktop esteso: il mouse, la
tastiera (opzionale) e gli appunti di testo. Il trascinamento dei file non è
ancora incluso.

## Come funziona

- **Sorgente**: il computer con il mouse fisico. Controlla dove si trova il
  cursore, lo passa a un altro computer quando tocca un bordo che confina con
  il suo schermo, e inoltra gli eventi al computer che lo possiede.
- **Client**: i computer che ricevono il cursore. Iniettano gli eventi e
  segnalano alla sorgente quando il cursore spinge contro un proprio bordo.
- **Disposizione**: ogni computer comunica i propri monitor (pixel logici). Il
  layout li colloca su un unico piano globale in due dimensioni; si passa da un
  computer all'altro solo dove i rettangoli si toccano davvero (con schermi di
  altezze diverse si passa solo nel tratto in comune).
- **Sicurezza**: TLS 1.3 con autenticazione reciproca. Ogni computer ha un
  certificato autofirmato; i computer si riconoscono per impronta (pinning).
  L'associazione avviene una volta sola confrontando un codice di sei cifre
  mostrato su entrambi gli schermi (diverso su ciascun lato se qualcuno si
  inserisce nel mezzo). Se il collegamento cade mentre il cursore è altrove, il
  mouse locale viene subito liberato.

## Stato dei backend

| Sistema | Backend | Stato |
|---|---|---|
| Linux X11 | XInput/XTEST (Go puro) | provato end-to-end con due server X virtuali |
| Linux Wayland (qualsiasi compositore) | evdev + uinput | scritto, **non provato su hardware** (nell'ambiente di sviluppo manca `/dev/uinput`); i numeri ioctl sono verificati da test |
| Hyprland | evdev + socket IPC (posizione, monitor, warp) | scritto, non provato su un Hyprland reale |
| Windows | hook `WH_MOUSE_LL` + `SendInput` | compila per windows/amd64, non eseguito |
| macOS | `CGEventTap` + `CGEventPost` (cgo) | codice C controllato solo contro dichiarazioni di prova; non compilato con l'SDK Apple, non eseguito |

Tutto il resto (layout, protocollo, TLS, associazione, motore) è coperto da
test automatici, anche con rilevamento di race.

## Wayland: cosa c'è da sapere

evdev fornisce solo movimenti relativi: la posizione reale del cursore non è
nota. Senza un adattatore del compositore la posizione viene **stimata**
sommando i movimenti, e questo è preciso solo con profilo di accelerazione
piatto (`accel_profile = flat`). Con Hyprland la posizione è esatta (IPC).
Adattatori nativi per Core:WM (ION), GNOME/KDE (portale InputCapture con libei)
e Niri sono il passo successivo. I touchpad non sono ancora catturati.
Serve indicare la dimensione dello schermo se il compositore non ne ha un
adattatore: `crosspointerd config set screen 2560x1440`.

Installazione rapida su Linux: `packaging/install.sh` compila e installa demone, interfaccia grafica, voce di menu, regola udev e servizio systemd utente (`--system`, `--prefix`, `--no-gui`, `--uninstall`). Su Windows `packaging/crosspointer.iss` (Inno Setup 6) produce l'installer; vedi le istruzioni di compilazione nell'intestazione del file.

## Configurazione guidata

`crosspointer` apre da solo la procedura al primo avvio (e dal pulsante «Configurazione guidata…»). Su ogni computer, prima sulla Sorgente poi sui Client:

1. **Ruolo e nome**: Sorgente (ha il mouse) o Client.
2. **Controlli**: rete, porte libere (Sorgente), schermi, sistema di input (permessi, compositore compatibile). Ogni problema è spiegato con il rimedio; le impostazioni avanzate permettono di scegliere il backend o la dimensione dello schermo.
3. **Associazione**: solo la Sorgente ammette nuovi computer nel gruppo. La Sorgente attende («Attendi un computer»), il Client scrive l'indirizzo IP e preme «Associa»; su entrambi compare lo stesso codice da confermare. Prima dell'associazione il Client verifica che la Sorgente sia raggiungibile e spiega se manca l'ascolto o c'è un firewall.
4. **Avvio e verifica**: il programma parte e conferma il collegamento; se il Client non si collega entro 20 secondi spiega perché (sorgente non avviata, firewall, associazione rifiutata).

Il testo dell'interfaccia e il registro sono selezionabili e copiabili («Copia log»).

Rete: servono due porte TCP raggiungibili sull'altro computer, 24801 (associazione, solo mentre si associa) e 24800 (collegamento, sulla sorgente). `crosspointerd id` (o `crosspointer id`) mostra indirizzi, porte e impronta; `crosspointerd check HOST[:PORT]` e il pulsante «Verifica» dell'interfaccia distinguono «nessun programma in ascolto» da «bloccato dal firewall / indirizzo sbagliato».

Permessi Linux per evdev/uinput (li imposta `install.sh`). Un **client** con backend evdev (Niri, Hyprland, Sway...) ha bisogno solo di `/dev/uinput`: la regola udev lo concede all'utente della sessione attiva, senza gruppi né nuovo login. Una **sorgente** evdev legge anche mouse e tastiera, quindi serve il gruppo `input`.

```sh
sudo cp packaging/70-crosspointer.rules /etc/udev/rules.d/
echo uinput | sudo tee /etc/modules-load.d/crosspointer.conf   # modulo a ogni avvio
sudo modprobe uinput
sudo udevadm control --reload && sudo udevadm trigger --subsystem-match=misc --sysname-match=uinput
sudo usermod -aG input $USER                                     # solo per una sorgente evdev, poi nuovo login
```

Leggere `/dev/input` equivale a poter registrare ciò che si digita: l'accesso
va concesso solo a utenti fidati.

## Compilare

Richiede Go 1.24 o successivo. Il demone da riga di comando è Go puro su Linux
e Windows (`CGO_ENABLED=0`); su macOS usa cgo. La GUI usa Fyne e richiede cgo.

```sh
go build -o crosspointerd ./cmd/crosspointerd     # demone (CLI)
go build -o crosspointer  ./cmd/crosspointer      # interfaccia grafica
go test ./...                               # i test X11 richiedono Xvfb
```

Dipendenze di sviluppo della GUI su Linux:

- Debian/Ubuntu: `libgl1-mesa-dev xorg-dev libwayland-dev wayland-protocols libxkbcommon-dev`
- Fedora/RHEL: `mesa-libGL-devel libXcursor-devel libXrandr-devel libXinerama-devel libXi-devel libXxf86vm-devel wayland-devel libxkbcommon-devel`
- Arch: `mesa libxcursor libxrandr libxinerama libxi libxkbcommon wayland wayland-protocols`

(solo l'elenco Debian/Ubuntu è stato verificato nell'ambiente di sviluppo.)

## Uso rapido (due computer)

Sul computer con il mouse (sorgente):

```sh
crosspointerd config set role source
crosspointerd pair listen          # ammette un client: mostra il codice, conferma con "y" se coincide
crosspointerd source
```

Sull'altro computer:

```sh
crosspointerd config set source_addr IP_SORGENTE
crosspointerd pair connect IP_SORGENTE
crosspointerd client
```

Il client appare automaticamente a destra della sorgente; per cambiare lato:

```sh
crosspointerd layout place NOME_CLIENT left NOME_SORGENTE
```

Oppure usare `crosspointer` (GUI): scheda Stato per avviare, Associazione per
associare, Disposizione per trascinare i computer l'uno accanto all'altro.

Porte: 24800/tcp (sessione) e 24801/tcp (solo durante l'associazione). Basta scrivere l'indirizzo IP: la porta si aggiunge da sola. Per cambiarle su tutti i computer: `crosspointerd config set port N` e `config set pair_port N` (nel file `config.json` sono `listen` e `pair_addr`); nella GUI c'è una casella «porta» accanto a ogni indirizzo. Un indirizzo scritto come `IP:PORTA` usa quella porta.

## Note di sicurezza

- Solo i computer associati possono collegarsi; la revoca è `crosspointerd trust remove`.
- Un computer non può farsi passare per un altro già connesso (l'identità è legata all'impronta).
- Il traffico trasporta ogni movimento e clic: usare solo reti che si controllano o,
  meglio, una VPN; la porta 24800 non va esposta a Internet.
- macOS: concedere Accessibilità e Monitoraggio input all'applicazione.
- Windows: per controllare anche le finestre con privilegi elevati, eseguire con privilegi elevati.

## Tastiera condivisa

La tastiera del sorgente segue il mouse: i tasti vanno al computer in cui si trova il puntatore. È attiva di default su tutti i computer; si spegne sul sorgente ("condividi la tastiera") o su un singolo client ("accetta la tastiera").

- Interfaccia grafica: casella "Tastiera" nella pagina dei controlli.
- Da terminale: `crosspointerd config set keyboard off` (oppure `on`); `crosspointerd id` mostra lo stato.
- Uscita di emergenza: **Ctrl sinistro + Alt sinistro + Bloc Scorr** sul sorgente rilascia subito mouse e tastiera.
- GNOME/KDE (portal): il consenso del desktop include la tastiera. macOS: serve anche il permesso Monitoraggio input.
- ION: serve la patch aggiornata (`ion-condivisione-mouse.patch`, comandi `share-keys` e `share-key`).

## Appunti condivisi

Il testo copiato su un computer si incolla su qualunque altro: si copia dove si trova il mouse, ci si sposta, si incolla. Il testo **passa in rete solo quando lo si incolla**: alla copia viaggia soltanto l'avviso "ci sono appunti nuovi su quel computer", e il contenuto resta dov'era finché un programma non lo chiede. Tra due client passa attraverso la sorgente, sulla stessa connessione cifrata. Il contenuto non finisce mai nei log.

- È attiva di default; si spegne con la casella "Appunti" nella GUI o con `crosspointerd config set clipboard off` (vale per quel computer: perché il testo passi, devono averla accesa entrambi).
- Solo testo, fino a 4 MiB.
- Se il computer dove è stato copiato il testo non risponde, l'incolla attende al massimo 2 secondi e poi non incolla nulla.
- I gestori di appunti (Klipper, CopyQ, la cronologia Win+V, cliphist...) leggono subito ogni nuova copia: con uno di loro attivo il testo viaggia già quando il cursore arriva, non all'incolla.
- Sistemi: X11, Windows, macOS e i compositori Wayland che offrono il protocollo *data-control* (`ext-data-control-v1` o `wlr-data-control`): Core:WM/ION (non serve nessuna patch: ION lo offre già), Niri, Sway, Hyprland e gli altri basati su wlroots. Il log all'avvio dice se gli appunti sono condivisi e, se no, perché. Su GNOME e KDE, quando il compositore non offre il protocollo, gli appunti passano dal portale del desktop (backend `portal`, xdg-desktop-portal 1.18 o successivo con il supporto agli appunti nel portale del desktop): sul client usano la stessa sessione di controllo remoto del mouse; sulla sorgente ne aprono una solo per gli appunti, quindi all'avvio il desktop chiede un consenso in più.
- Prove: X11, Sway e ION con i test automatici (anche tra due computer veri, sorgente X11 e client ION); Windows e macOS a ogni push sui test di GitHub (copia, lettura e incolla differito con `pbpaste`). Il portale è provato con un portale simulato nei test. Niri, GNOME, KDE e Windows/macOS su un desktop non sono ancora stati provati a mano.

## Avvio in background all'accesso

Nella GUI, Opzioni avanzate › «Avvia CrossPointer in background all'accesso al sistema»: a ogni accesso CrossPointer parte nascosto nell'area di notifica e avvia subito la condivisione, nel ruolo (sorgente o client) e nel contesto salvati. Aprendolo a mano compare la copia già attiva. Da riga di comando `crosspointerd autostart on|off|status` fa lo stesso con il servizio senza finestra (`crosspointerd run`), utile sui computer senza area di notifica.

- **Linux:** unità utente systemd `crosspointer-autostart.service` (`~/.config/systemd/user`), abilitata su `default.target`. Parte al login; finché la sessione grafica (Core:WM, Niri, GNOME, KDE...) non ha passato a systemd `WAYLAND_DISPLAY`/`DISPLAY` esce con codice 4 e systemd riprova ogni 5 secondi. Senza systemd si usa la voce XDG `~/.config/autostart/crosspointer.desktop`.
- **Windows:** valore `CrossPointer` nella chiave `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`.
- **macOS:** LaunchAgent `~/Library/LaunchAgents/io.github.guidocauli.crosspointer.plist`.

«All'avvio del sistema» vuol dire all'accesso dell'utente: prima del login non c'è una sessione grafica in cui muovere il cursore o scrivere.

## Area di notifica e notifiche

- La GUI ha l'icona nell'area di notifica (tray) su Linux, Windows e macOS, con il menu «Mostra CrossPointer», «Avvia/Ferma» ed «Esci». Chiudere la finestra la nasconde nel tray e la condivisione continua; si esce solo da «Esci».
- Avvio ridotto: opzione «Parti ridotto nell'area di notifica» nella scheda Stato, oppure `crosspointer --minimized` (`-m`). Con «Avvia la condivisione all'apertura» il programma parte da solo, utile come avvio automatico della sessione. Al primo avvio (nessun computer associato) la finestra si mostra comunque.
- Notifiche: collegamento e perdita della sorgente (client), computer che si collegano o si scollegano (sorgente) ed errori di avvio. Si inviano sul bus D-Bus di sessione (`org.freedesktop.Notifications`) su Linux e con il sistema su Windows e macOS; si disattivano dalla scheda Stato.
- Linux: serve un desktop che ospiti le icone (StatusNotifier: KDE, Cinnamon, XFCE, Niri con waybar/tray, GNOME con l'estensione AppIndicator). Se non c'è, il programma lo rileva: la finestra non si nasconde e chiuderla esce, così non resta irraggiungibile.

## Contesti

Un contesto è uno scenario di rete a sé: ha la propria configurazione (ruolo, indirizzi, porte, tastiera, backend, schermo), la propria **identità** (certificato: un contesto non rivela agli altri la sua impronta), i propri computer associati e la propria disposizione. Se ne può avere quanti si vuole, ma ne è attivo **uno solo** alla volta, sia come sorgente sia come client. Il nome è solo un'etichetta locale: sorgente e client scelgono liberamente il proprio. Il contesto `default` è la cartella di configurazione di sempre, quindi un'installazione esistente continua a funzionare; gli altri stanno in `contexts/NOME`.

- GUI: selettore «Contesto» in alto, «Gestisci contesti...» (nuovo, rinomina, elimina, regola di rete) e sottomenu «Contesto» nel tray. Cambiando contesto la condivisione in corso si ferma e riparte nel nuovo; un contesto nuovo apre la configurazione guidata, perché non ha ancora computer associati.
- Riga di comando: `crosspointerd context list|current|new NOME [DA]|use NOME|rename|remove`; `-context NOME` (o `CROSSPOINTER_CONTEXT`) fissa un contesto per quell'esecuzione. Un demone o una GUI già in funzione seguono `context use` da soli (entro pochi secondi).
- Cambio automatico: `crosspointerd context rule NOME net=192.168.1.0/24 ssid=Ufficio` (senza argomenti usa la rete attuale). Il contesto si attiva da solo all'avvio e quando la rete cambia; si disattiva con `context auto off` o dalla GUI. Con `-context` il cambio automatico è disattivato. L'SSID si legge con `nmcli`/`iwgetid` (Linux), `networksetup` (macOS) o `netsh` (Windows).
- Il contesto attivo non si può eliminare né rinominare; eliminare un contesto cancella anche la sua identità e i suoi computer associati.

## Più client e scollegamenti

- Si possono associare quanti client si vuole: l'associazione si ripete per ciascuno (GUI: scheda «Computer»; CLI: `pair listen` sul sorgente e `pair connect` sul client). Ogni nuovo client si dispone a destra dei precedenti, poi lo si sposta nell'editor della disposizione.
- Quando un client si scollega (spento, rete persa, `trust remove`), gli schermi rimasti si riuniscono: i computer che erano collegati al resto solo attraverso quello che se n'è andato scorrono, tutti insieme e mantenendo la loro forma, fino a toccare il gruppo principale, così il cursore non trova buchi nelle coordinate. La disposizione scelta dall'utente resta salvata intatta: quando il client torna riprende il suo posto e gli altri si riaprono.
- Il cursore non finisce mai su un computer scollegato; se lo scollegamento avviene mentre il cursore è lì, il mouse e la tastiera tornano subito al sorgente.

## Ricerca delle sorgenti sulla rete

La sorgente, mentre è attiva, risponde alle ricerche dei client sulla sua rete (UDP 24802; `discovery_port` in `config.json` per cambiarla, `no_discovery: true` per spegnerla).

- **Client già associato:** se non ha l'indirizzo della sorgente o non la raggiunge più (indirizzo cambiato, altra rete), la cerca da solo e si collega. Il campo «Sorgente» della GUI può restare vuoto.
- **Ricerca manuale:** «Cerca...» accanto all'indirizzo della sorgente, «Cerca la sorgente...» in «Aggiungi un computer», «Cerca sulla rete...» nella configurazione guidata, `crosspointerd discover` da riga di comando. L'elenco dice quali sorgenti sono già associate.
- **Sicurezza:** la ricerca trova un indirizzo, non dà fiducia. Il client usa da solo solo una sorgente la cui impronta è tra quelle fidate (e, se è legato a una sorgente, solo quella); la connessione TLS verifica comunque l'impronta. Una sorgente nuova richiede sempre l'associazione con il codice. La sorgente risponde solo ai computer delle proprie reti (e, se ascolta su un solo indirizzo, solo a quella rete), a ciascuno al massimo 5 volte al secondo, con una risposta non più grande del necessario.

## Una sola sorgente

Solo la sorgente ammette nuovi computer nel gruppo: «Accetta un nuovo client» (CLI `pair listen`) esiste solo sulla sorgente, e un client può solo chiedere l'ingresso («Chiedi l'ingresso alla sorgente», CLI `pair connect`). L'associazione scambia i ruoli prima di mostrare il codice e rifiuta due client fra loro o due sorgenti: un client non può aggiungere altri computer al gruppo.

Ci può essere una sola sorgente. Il sorgente rifiuta chi si presenta a sua volta come sorgente, e un client rifiuta chi risponde come client. Inoltre il client si lega alla prima sorgente con cui si collega (identità, non solo indirizzo): se all'indirizzo configurato risponde un altro computer, la connessione è rifiutata con un messaggio esplicito. Cambiando `source_addr` il client si rilega alla nuova sorgente.

## Risoluzione dei problemi

- **Una sola copia per sistema:** sullo stesso computer può essere attiva una sola copia di CrossPointer, qualunque sia l'utente, la configurazione o il contesto. La GUI e il servizio `crosspointerd@...` non possono girare insieme: il secondo si ferma dicendo chi è già attivo (il servizio esce con codice 3 e systemd non lo riavvia). Aprire la GUI una seconda volta riporta in primo piano quella già aperta (Linux e macOS).
- **Disconnessioni:** il log del client riporta il motivo dato dal sorgente (per esempio "replaced by a newer connection of the same computer": due computer con la stessa identità). Un errore momentaneo nell'iniettare mouse o tasti non chiude più la sessione.
- **Tastiera:** il log del sorgente dice, per ogni client che si collega, se la tastiera lo segue e, se no, perché (opzione spenta sul sorgente o sul client, backend che non può catturare o digitare). Con evdev le tastiere già catturate da altri programmi (keyd, kanata...) vengono saltate e si cattura la loro tastiera virtuale.

## Log e debug

Il log normale riporta collegamenti, scollegamenti, stato della tastiera ed errori. I passaggi del cursore tra i computer compaiono solo in modalità debug: opzione «Debug» nelle Opzioni avanzate della GUI, `crosspointerd config set debug on`, `crosspointerd -debug source|client` oppure `CROSSPOINTER_DEBUG=1`.

## Rete lenta

I movimenti del mouse partono al massimo ogni 4 ms (sommati), mentre tasti, pulsanti e rotella partono subito: un mouse a 1000 Hz non diventa 1000 pacchetti al secondo. La sorgente misura il tempo di andata e ritorno verso ogni client (ogni 5 secondi; in debug lo scrive nel log) e, se supera 80 ms, avvisa: su un collegamento così il cursore scatta, e con Wayland un tasto può ripetersi sul client perché il rilascio arriva dopo che l'applicazione ha cominciato a ripeterlo. Meglio il cavo o una Wi-Fi senza risparmio energetico.

## Limiti noti di questa versione

- Niente trascinamento di file; tastiera e appunti sono opzionali (vedi sopra). Appunti: solo testo.
- Tastiera: i tasti viaggiano come tasti fisici e ogni computer applica il proprio layout. Un tasto tenuto premuto mentre il mouse cambia schermo può restare incastrato su X11/evdev (Windows e macOS lo gestiscono). Windows non permette di catturare Ctrl+Alt+Canc e alcune combinazioni col tasto Windows. Backend portal: la tastiera è catturata insieme al puntatore per tutta la sessione. macOS e Windows reali non sono stati provati.
- Topologia a stella con un'unica sorgente; la scoperta automatica (mDNS) e più
  mouse fisici su macchine diverse non ci sono ancora.
- Con DPI diversi tra computer, le coordinate sono pixel logici (macOS e
  Hyprland) o fisici (Windows, X11): da rifinire.
- Lo scorrimento "naturale" di macOS inverte il segno della rotella inoltrata.

## Adattatore nativo ION (Core:WM)

Dentro una sessione Core:WM il backend `ion` (selezione automatica, o `config set backend ion`) parla con il socket IPC del compositore (`COREWM_SOCK`): posizione esatta, warp assoluto, input sintetico e presa del mouse fisico, senza permessi su `/dev/input` o `/dev/uinput`. Il lato compositore sta in `compositor/src/condivisione.rs` di corewm (patch `ion-condivisione-mouse.patch`: comandi IPC `share-*`). La presa dura quanto il canale eventi: se il demone muore, il mouse torna al desktop.

Test dal vivo (ION annidato su Xvfb, `xdotool` come mouse fisico): `CROSSPOINTER_ION_DISPLAY=:97 go test ./internal/input ./cmd/crosspointerd -run ION`. Test sotto Wine: `CROSSPOINTER_WINE=1 go test ./cmd/crosspointerd -run Wine`.

## Adattatori per ambiente

| Ambiente | Monitor | Posizione | Warp | Mouse fisico / iniezione | Stato |
|---|---|---|---|---|---|
| X11 | XRandR | reale | reale | XTEST + grab del puntatore | provato (Xvfb) |
| Core:WM (ION) | IPC `outputs` | reale | reale | IPC `share-*` (presa e iniezione nel compositore) | provato (ION annidato) |
| Hyprland | IPC `j/monitors` | reale | `movecursor` | evdev + uinput | non provato |
| Sway | IPC i3 `get_outputs` | stimata | `seat - cursor set` | evdev + uinput | monitor e warp provati (Sway headless) |
| Niri | IPC `Outputs` | stimata | uinput assoluto | evdev + uinput | risposta IPC simulata, non provato su Niri |
| GNOME / KDE (Wayland) | portal: regioni libei / zone | virtuale | libei assoluto (RemoteDesktop) | InputCapture a barriere (nessun polling) | codice provato con un portal simulato e libeis reale; da provare su sessione reale (GNOME ≥ 45, Plasma ≥ 6.1) |
| Windows | GetSystemMetrics | reale | SetCursorPos | hook WH_MOUSE_LL + SendInput | provato sotto Wine |
| macOS | CoreGraphics | reale | CGWarp | event tap + CGEventPost | mai compilato con l'SDK vero |

Con «stimata» la posizione è la somma dei movimenti, riallineata a ogni warp: esatta solo con accelerazione piatta. 
## GNOME e KDE (backend `portal`)

Selezionato in automatico su sessioni Wayland GNOME/KDE (o con `-backend portal`). Il protocollo libei è implementato in Go puro (`internal/ei`), senza cgo né libei.so.

- **Client**: portal `RemoteDesktop` (dispositivo puntatore) → socket EIS → movimento assoluto/relativo, pulsanti, rotella. Gli schermi sono le regioni offerte dal compositore.
- **Source**: portal `InputCapture` con barriere sui bordi che portano a computer collegati; quando il cursore tocca una barriera il compositore cede il mouse (`Activated`) e gli eventi arrivano come ricevitore EIS. Al rientro `Release` rimette il cursore 3 px dentro il bordo da cui è uscito. Se le barriere cambiano la sessione viene ricreata (serve su GNOME 46).
- Al primo avvio il sistema chiede il permesso con una finestra di dialogo.

Test: `go test ./internal/ei ./internal/input -run 'Portal|Sender|Receiver'` (richiede gcc, libeis e dbus-daemon, altrimenti i test vengono saltati).

## Licenza

CrossPointer - Guido Cauli <guido.cauli@gmail.com>. Software libero, distribuito con licenza GNU GPL versione 3 (vedi `LICENSE`).

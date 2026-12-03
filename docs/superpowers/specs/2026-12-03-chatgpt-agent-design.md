# Immich → ChatGPT : préparation de montages photo

Date : 2026-12-03 · Statut : validée par Thomas le 2026-12-03

Projet : **chatgpt-agent**, dépôt GitHub public `rclsilver/chatgpt-agent` (choix de
Thomas). Domaine : `chatgpt-agent.betrancourt.net` (choix de Claude).

## Intention

Thomas réalise souvent des montages photo avec ChatGPT (interface web), à partir de
photos stockées dans son Immich (photos.betrancourt.net). Aujourd'hui, il doit chaque
fois télécharger la photo depuis Immich puis la renvoyer dans ChatGPT. Il ajoute parfois
une photo prise sur son téléphone.

Le but est de supprimer ces manipulations. Depuis Firefox sur PC, il choisit des photos
(d'une ou plusieurs personnes, et éventuellement du téléphone), clique sur un bouton, et
se retrouve dans une nouvelle conversation ChatGPT avec ces photos déjà jointes.

## Objectifs

- Garder une liste de **personnes enregistrées**, choisies parmi les personnes reconnues
  par Immich (reconnaissance faciale).
- Pour une personne, **parcourir ses photos Immich** et en **mettre de côté** certaines :
  la photo est mémorisée avec la personne et sert de « favori pour montage ».
- Avoir un **panier** de plusieurs photos : photos mises de côté, photos Immich ou
  photos du téléphone.
- Un bouton **« Ouvrir dans ChatGPT »** ouvre une nouvelle conversation sur chatgpt.com
  et y dépose toutes les photos du panier en pièces jointes, en qualité originale.
  L'utilisateur écrit ensuite sa demande lui-même.
- Un **QR code** affiché dans l'extension : le téléphone le scanne, ouvre une page
  d'envoi et y envoie une ou plusieurs photos, qui apparaissent **en direct** dans le
  panier.
- Les photos envoyées depuis le téléphone sont **conservées dans le service** et
  réutilisables plus tard. Elles ne sont pas envoyées dans Immich.
- Utilisable depuis plusieurs PC : les données sont côté serveur, pas dans le navigateur.

## Non-objectifs

- Aucun appel à l'API OpenAI, ni aucun coût à l'usage. ChatGPT reste utilisé via son
  interface web, avec l'abonnement de l'utilisateur.
- Pas de récupération automatique du montage produit par ChatGPT.
- Pas d'écriture dans Immich (ni envoi, ni modification d'albums ou de personnes).
- Pas de Chrome ni de mobile pour l'extension : Firefox desktop uniquement.
- Multi-utilisateur hors périmètre : un seul utilisateur (Thomas).

## Anti-objectifs (échec même si « ça marche »)

- Devoir encore télécharger ou glisser les fichiers à la main dans ChatGPT.
- Envoyer à ChatGPT une vignette dégradée au lieu de l'original.
- La clé API Immich exposée dans le navigateur, ou la page d'envoi du téléphone
  utilisable par n'importe qui sans limite de temps.

## Contraintes

- ChatGPT web n'accepte pas de pièces jointes via l'URL : seul `?q=` pré-remplit le
  texte. Le dépôt des fichiers se fait donc par un content script de l'extension sur
  chatgpt.com, qui alimente le champ fichier ou simule un glisser-déposer. Cette partie
  **dépend du DOM de ChatGPT** et cassera quand OpenAI le modifiera. Elle doit être
  isolée dans un seul module, facile à corriger.
- Homelab : cluster Kubernetes géré en Terraform (`home-deployment/home-deployment-kubernetes`),
  ingress Traefik, Keycloak pour l'authentification (OIDC), secrets en SOPS, Immich
  déjà déployé dans le cluster.
- Le service doit être joignable depuis le téléphone pour l'envoi par QR code.
- **Un seul compte Immich** (celui de Thomas) : une seule clé API, une seule liste de
  personnes.
- **Accès depuis partout** : le PC comme le téléphone peuvent être hors du réseau de la
  maison. Le service est donc exposé sur Internet via Traefik (pas de middleware
  `local-only`). Toute l'API est protégée par Keycloak, sauf la page d'envoi du
  téléphone, protégée par un jeton temporaire et limitée en débit.
- Langages déjà utilisés par Thomas : Go pour les services (pønskelisten, ai-compose).

## Approches envisagées

- **A. Extension Firefox + petit service dans le homelab** — *retenue par Thomas.*
  Panneau latéral Firefox (sidebar) ouvert à côté de ChatGPT. Le service garde la clé
  Immich, les personnes et photos mises de côté, les photos du téléphone, et sert la page
  d'envoi du QR code. Avantages : QR code en direct, données partagées entre PC, clé
  Immich protégée. Inconvénient : un service de plus à maintenir.
- B. Extension seule, sans serveur : rien à déployer, mais pas de QR en direct (il
  faudrait passer par la sauvegarde automatique d'Immich) et des données propres à chaque
  PC. Écartée.
- C. Appli web dans le homelab + extension minimale (dépôt dans ChatGPT seulement) : même
  serveur que A, mais il faut jongler entre deux onglets. Écartée : le panneau latéral
  colle mieux à l'usage.
- (API OpenAI : écartée d'emblée, Thomas ne veut pas payer à l'usage.)

## Conception retenue

### Service (Go)

- Déployé dans `home-deployment-kubernetes/apps` (Terraform, même style que les autres
  apps), derrière Traefik, avec un certificat comme les autres ingress.
- Authentification de l'extension via Keycloak (client OIDC dédié, créé en Terraform
  comme `auth.client.home-genie.tf`). *Choix de Claude.*
- Parle à Immich avec une clé API stockée en secret SOPS (lecture seule : personnes,
  assets d'une personne, téléchargement des originaux et des vignettes).
- Stocke : personnes enregistrées (id Immich + nom), photos mises de côté (id d'asset
  Immich + personne), photos du téléphone (fichiers + métadonnées), panier courant.
  *Choix de Claude :* SQLite et un volume persistant, inclus dans la sauvegarde restic
  existante du homelab.
- Sert la page mobile d'envoi : URL avec un jeton aléatoire valable quelques minutes
  (*choix de Claude : 10 min*), réutilisable pendant cette durée pour plusieurs photos,
  sans connexion Keycloak. Taille et formats limités (JPEG, PNG, HEIC, WebP).
- Notifie l'extension en direct (*choix de Claude : SSE*) quand une photo arrive.
- Sert les originaux à l'extension (proxy vers Immich), pour que ChatGPT reçoive la
  pleine qualité. Les HEIC sont convertis en JPEG au moment du dépôt si ChatGPT les
  refuse.

### Règles fixées par Claude (à vérifier)

- **Photos seulement** : les vidéos sont masquées. Les originaux sont envoyés tels quels
  si ChatGPT accepte leur format et leur taille. Sinon (RAW, HEIC refusé, fichier trop
  gros), ils sont réencodés en JPEG haute qualité **à la résolution d'origine**, jamais
  en vignette. Une photo dans ce cas est signalée dans le panier.
- **Taille du panier** : limitée au nombre maximal de pièces jointes par message dans
  ChatGPT (10 aujourd'hui, valeur réglable). Au-delà, l'ajout est refusé avec un
  message. « Dépôt réussi » signifie que toutes les pièces jointes sont visibles dans le
  champ de saisie de ChatGPT.
- **ID d'extension fixe** déclaré dans le manifeste (`browser_specific_settings`). Il
  sert à la redirection Keycloak (`browser.identity.launchWebAuthFlow`) et à la
  signature AMO. La signature se fait avec le compte Mozilla de Thomas, d'abord à la
  main (`web-ext sign`), sans CI.

### Extension Firefox

- Panneau latéral (`sidebar_action`) :
  - Personnes enregistrées, et « + Ajouter » pour choisir dans la liste des personnes
    Immich (avec leur visage).
  - Vue d'une personne : ses photos mises de côté en haut, puis la grille de ses photos
    Immich (vignettes, défilement paginé, les plus récentes d'abord). Un clic met une
    photo de côté ou l'en retire. Une action l'ajoute au panier.
  - Section « Téléphone » : les photos reçues par QR code, réutilisables.
  - Panier : plusieurs photos, retrait possible ; bouton QR ; bouton « Ouvrir dans
    ChatGPT ».
- « Ouvrir dans ChatGPT » : ouvre un nouvel onglet chatgpt.com (nouvelle conversation),
  attend que le champ de saisie soit prêt, puis le content script y dépose les fichiers.
  Le panier est vidé après un dépôt réussi. *Choix de Claude :* le panier n'est vidé
  qu'après confirmation du dépôt, pour ne rien perdre si ça échoue.
- Distribution : extension signée en mode « non listée » sur addons.mozilla.org, pour
  l'installer de façon permanente sans la publier. *Choix de Claude.*

Croquis du panneau :

```
┌ Panneau ─────────────────┐
│ Personnes  [+ Ajouter]   │
│  Marie · Paul · Léa      │
│ ── Marie ──              │
│  ★ mises de côté (3)     │
│  ▦▦▦▦ photos Immich      │
│ ── Téléphone (5) ──      │
│ ── Panier (2) ──  [QR]   │
│  ▣ Marie  ▣ 📱 téléphone │
│  [Ouvrir dans ChatGPT]   │
└──────────────────────────┘
```

## Laissé au constructeur

- Bibliothèques Go et frontend de l'extension (rester simple : HTML/JS sans framework
  lourd acceptable).
- Détails du mécanisme de dépôt dans ChatGPT (champ fichier contre événement drop),
  choisis après essai sur la page réelle.
- Purge éventuelle des photos du téléphone (aucune pour l'instant : conservation
  illimitée, suppression manuelle depuis le panneau).

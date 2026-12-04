// Phone upload page: sends the chosen photos one by one to the page's own URL
// and shows a result per photo. No framework, no inline script (CSP).
"use strict";

(function () {
  var MAX_BYTES = 20 * 1024 * 1024;
  var EXPIRED = "Lien expiré, rescanne le QR code";

  var form = document.getElementById("form");
  var input = document.getElementById("photos");
  var send = document.getElementById("send");
  var status = document.getElementById("status");
  var results = document.getElementById("results");
  var expired = false;

  function setStatus(text, isError) {
    status.textContent = text;
    status.className = isError ? "error" : "";
  }

  input.addEventListener("change", function () {
    send.disabled = expired || input.files.length === 0;
    setStatus("", false);
  });

  function addRow(file) {
    var li = document.createElement("li");
    var img = document.createElement("img");
    img.alt = "";
    var url = URL.createObjectURL(file);
    img.src = url;
    img.addEventListener("load", function () { URL.revokeObjectURL(url); });
    img.addEventListener("error", function () { URL.revokeObjectURL(url); });
    var text = document.createElement("div");
    var name = document.createElement("div");
    name.className = "name";
    name.textContent = file.name || "photo";
    var msg = document.createElement("div");
    msg.className = "msg";
    msg.textContent = "En attente…";
    text.appendChild(name);
    text.appendChild(msg);
    li.appendChild(img);
    li.appendChild(text);
    results.insertBefore(li, results.firstChild);
    return function (message, kind) {
      msg.textContent = message;
      msg.className = "msg " + kind;
    };
  }

  function minutes(retryAfter) {
    var s = parseInt(retryAfter, 10);
    return isNaN(s) ? 10 : Math.max(1, Math.ceil(s / 60));
  }

  // describe turns one POST answer into [message, kind].
  function describe(status, body, retryAfter) {
    if (status === 200 && body && body.stored > 0) {
      if (body.addedToCart > 0) return ["Ajoutée au panier", "ok"];
      if (body.cartFull) return ["Panier plein : photo gardée dans Téléphone", "warn"];
      return ["Gardée dans Téléphone", "ok"];
    }
    switch (status) {
      case 410: return [EXPIRED, "error"];
      case 413: return ["Photo trop lourde (20 Mo maximum)", "error"];
      case 415: return ["Format non pris en charge : envoie une photo JPEG, PNG ou WebP", "error"];
      case 429: return ["Trop d'envois, réessaie dans " + minutes(retryAfter) + " min", "error"];
      default: return ["Échec de l'envoi (" + status + ")", "error"];
    }
  }

  function uploadOne(file) {
    var show = addRow(file);
    if (file.size > MAX_BYTES) {
      show("Photo trop lourde (20 Mo maximum)", "error");
      return Promise.resolve();
    }
    show("Envoi…", "");
    var data = new FormData();
    data.append("photos", file, file.name || "photo");
    return fetch(window.location.pathname, { method: "POST", body: data, credentials: "omit" })
      .then(function (resp) {
        return resp.json().catch(function () { return null; }).then(function (body) {
          var d = describe(resp.status, body, resp.headers.get("Retry-After"));
          show(d[0], d[1]);
          if (resp.status === 410) expired = true;
        });
      })
      .catch(function () {
        show("Échec de l'envoi, vérifie la connexion", "error");
      });
  }

  form.addEventListener("submit", function (ev) {
    ev.preventDefault();
    var files = Array.prototype.slice.call(input.files);
    if (files.length === 0 || expired) return;
    send.disabled = true;
    input.disabled = true;
    setStatus("Envoi de " + files.length + " photo(s)…", false);
    var chain = Promise.resolve();
    files.forEach(function (file) {
      chain = chain.then(function () { if (!expired) return uploadOne(file); });
    });
    chain.then(function () {
      input.value = "";
      input.disabled = expired;
      if (expired) {
        setStatus(EXPIRED, true);
      } else {
        setStatus("Terminé. Tu peux envoyer d'autres photos.", false);
      }
    });
  });
})();

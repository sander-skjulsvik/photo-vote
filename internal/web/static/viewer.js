// Photo viewer: opens a photo over the page, with zoom, panning and arrows.
//
// Without this script, every photo is still a link that opens the image in a
// new tab, so the page works the same way, only with fewer comforts.
//
// Zoom: double-click or double-tap, the mouse wheel, pinch, or + and -.
// Move a zoomed photo by dragging. Arrow keys or a swipe go to the next or
// previous photo, and Escape closes the viewer.
"use strict";

(() => {
  const links = Array.from(document.querySelectorAll(".items .photo-link"));
  if (links.length === 0 || typeof HTMLDialogElement !== "function") {
    return;
  }

  const maxScale = 5;
  const tapScale = 2.5;
  const doubleTapMs = 300;
  const tapSlop = 10; // pixels a pointer can move and still count as a tap
  const swipeMin = 60; // pixels a swipe must travel to change photo

  const make = (tag, className) => {
    const node = document.createElement(tag);
    if (className) node.className = className;
    return node;
  };
  const makeButton = (className, label, text) => {
    const b = make("button", className);
    b.type = "button";
    b.setAttribute("aria-label", label);
    b.textContent = text;
    return b;
  };

  const dialog = make("dialog", "viewer");
  dialog.setAttribute("aria-label", "Photo viewer");
  const stage = make("div", "viewer-stage");
  const img = make("img");
  img.alt = "";
  img.draggable = false;
  stage.append(img);
  const caption = make("div", "viewer-caption");
  caption.setAttribute("aria-live", "polite");
  const prev = makeButton("viewer-prev", "Previous photo", "‹");
  const next = makeButton("viewer-next", "Next photo", "›");
  const close = makeButton("viewer-close", "Close", "×");
  dialog.append(stage, caption, prev, next, close);
  document.body.append(dialog);

  let index = 0;
  let opener = null;
  // The image is centred in the stage, then moved by (x, y) and scaled.
  let scale = 1;
  let x = 0;
  let y = 0;

  const apply = () => {
    if (scale <= 1.001) {
      scale = 1;
      x = 0;
      y = 0;
    } else {
      // Keep the image covering the stage where it's big enough to.
      const limitX = Math.max(0, (img.offsetWidth * scale - stage.clientWidth) / 2);
      const limitY = Math.max(0, (img.offsetHeight * scale - stage.clientHeight) / 2);
      x = Math.min(limitX, Math.max(-limitX, x));
      y = Math.min(limitY, Math.max(-limitY, y));
    }
    img.style.transform = `translate(${x}px, ${y}px) scale(${scale})`;
    dialog.classList.toggle("zoomed", scale > 1);
  };

  // zoomTo changes the scale while keeping the point (px, py) still. The point
  // is in pixels from the stage's top left corner.
  const zoomTo = (newScale, px, py) => {
    newScale = Math.min(maxScale, Math.max(1, newScale));
    const rect = stage.getBoundingClientRect();
    const cx = px - rect.width / 2;
    const cy = py - rect.height / 2;
    x = cx - (cx - x) * (newScale / scale);
    y = cy - (cy - y) * (newScale / scale);
    scale = newScale;
    apply();
  };
  const zoomAtCentre = (factor) => {
    zoomTo(scale * factor, stage.clientWidth / 2, stage.clientHeight / 2);
  };

  const show = (i) => {
    index = (i + links.length) % links.length;
    const link = links[index];
    scale = 1;
    apply();
    img.src = link.href;

    // The caption repeats the photo's heading and the owner's note, as text.
    const item = link.closest(".item");
    caption.replaceChildren();
    const title = make("strong");
    const heading = item && item.querySelector("h2");
    title.textContent = heading ? heading.textContent : `Photo ${index + 1}`;
    caption.append(title, ` · ${index + 1} of ${links.length}`);
    const note = item && item.querySelector(".owner-note");
    if (note) {
      const p = make("p");
      p.textContent = note.textContent.trim();
      caption.append(p);
    }

    prev.hidden = next.hidden = links.length < 2;
    // Load the neighbours, so stepping through is instant.
    for (const n of [index - 1, index + 1]) {
      new Image().src = links[(n + links.length) % links.length].href;
    }
  };

  const open = (i) => {
    opener = document.activeElement;
    show(i);
    document.documentElement.classList.add("viewer-open");
    dialog.showModal();
    close.focus();
  };

  dialog.addEventListener("close", () => {
    document.documentElement.classList.remove("viewer-open");
    img.removeAttribute("src");
    if (opener && typeof opener.focus === "function") opener.focus();
  });

  links.forEach((link, i) => {
    link.addEventListener("click", (event) => {
      // Let modified clicks open a tab, as a normal link would.
      if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) {
        return;
      }
      event.preventDefault();
      open(i);
    });
  });

  prev.addEventListener("click", () => show(index - 1));
  next.addEventListener("click", () => show(index + 1));
  close.addEventListener("click", () => dialog.close());
  img.addEventListener("load", apply);
  window.addEventListener("resize", () => dialog.open && apply());

  dialog.addEventListener("keydown", (event) => {
    switch (event.key) {
      case "ArrowLeft":
        if (scale > 1) return;
        show(index - 1);
        break;
      case "ArrowRight":
        if (scale > 1) return;
        show(index + 1);
        break;
      case "+":
      case "=":
        zoomAtCentre(1.5);
        break;
      case "-":
        zoomAtCentre(1 / 1.5);
        break;
      case "0":
        scale = 1;
        apply();
        break;
      default:
        return;
    }
    event.preventDefault();
  });

  stage.addEventListener(
    "wheel",
    (event) => {
      event.preventDefault();
      const rect = stage.getBoundingClientRect();
      zoomTo(scale * Math.exp(-event.deltaY * 0.002), event.clientX - rect.left, event.clientY - rect.top);
    },
    { passive: false },
  );

  // Pointer handling covers mouse, touch and pen alike: one pointer drags or
  // swipes, two pinch, and a quick second tap toggles the zoom.
  const pointers = new Map();
  let gesture = null;
  let lastTap = { time: 0, x: 0, y: 0 };

  const startGesture = () => {
    const pts = Array.from(pointers.values());
    const rect = stage.getBoundingClientRect();
    if (pts.length === 1) {
      gesture = { kind: "drag", sx: pts[0].x, sy: pts[0].y, ox: x, oy: y, moved: false };
    } else if (pts.length === 2) {
      const [a, b] = pts;
      gesture = {
        kind: "pinch",
        dist: Math.hypot(a.x - b.x, a.y - b.y),
        scale,
        px: (a.x + b.x) / 2 - rect.left,
        py: (a.y + b.y) / 2 - rect.top,
        moved: true,
      };
    }
  };

  stage.addEventListener("pointerdown", (event) => {
    if (event.pointerType === "mouse" && event.button !== 0) return;
    stage.setPointerCapture(event.pointerId);
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    startGesture();
  });

  stage.addEventListener("pointermove", (event) => {
    if (!pointers.has(event.pointerId) || !gesture) return;
    pointers.set(event.pointerId, { x: event.clientX, y: event.clientY });
    if (gesture.kind === "drag") {
      const dx = event.clientX - gesture.sx;
      const dy = event.clientY - gesture.sy;
      if (Math.hypot(dx, dy) > tapSlop) gesture.moved = true;
      if (scale > 1) {
        x = gesture.ox + dx;
        y = gesture.oy + dy;
        apply();
      }
    } else if (gesture.kind === "pinch" && pointers.size === 2) {
      const [a, b] = Array.from(pointers.values());
      const dist = Math.hypot(a.x - b.x, a.y - b.y);
      // Scale from the pinch's starting scale, around its starting midpoint.
      const target = gesture.scale * (dist / gesture.dist);
      zoomTo(target, gesture.px, gesture.py);
    }
  });

  const endPointer = (event) => {
    if (!pointers.has(event.pointerId)) return;
    const done = gesture;
    pointers.delete(event.pointerId);

    if (pointers.size > 0) {
      // A pinch became a one-finger drag. Don't treat its end as a tap.
      startGesture();
      if (gesture) gesture.moved = true;
      return;
    }
    gesture = null;
    if (!done || done.kind !== "drag" || event.type === "pointercancel") return;

    const dx = event.clientX - done.sx;
    const dy = event.clientY - done.sy;
    if (done.moved) {
      // A swipe on an unzoomed photo changes photo.
      if (scale === 1 && Math.abs(dx) > swipeMin && Math.abs(dx) > Math.abs(dy) * 1.5) {
        show(index + (dx < 0 ? 1 : -1));
      }
      return;
    }

    // A tap. Two in quick succession toggle the zoom at that point.
    const now = performance.now();
    const isDouble = now - lastTap.time < doubleTapMs && Math.hypot(event.clientX - lastTap.x, event.clientY - lastTap.y) < tapSlop * 3;
    lastTap = isDouble ? { time: 0, x: 0, y: 0 } : { time: now, x: event.clientX, y: event.clientY };
    if (isDouble) {
      const rect = stage.getBoundingClientRect();
      if (scale > 1) {
        scale = 1;
        apply();
      } else {
        zoomTo(tapScale, event.clientX - rect.left, event.clientY - rect.top);
      }
    } else if (event.target === stage && scale === 1) {
      // A single tap beside the photo closes the viewer, after the double-tap
      // window, so a double-tap there doesn't close it.
      const tapTime = now;
      setTimeout(() => {
        if (lastTap.time === tapTime && dialog.open) dialog.close();
      }, doubleTapMs);
    }
  };
  stage.addEventListener("pointerup", endPointer);
  stage.addEventListener("pointercancel", endPointer);
})();

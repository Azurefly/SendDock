<template>
 <svg viewBox="0 0 170 110" fill="none" aria-hidden="true" class="plane-art">
  <defs>
   <linearGradient id="paper" x1="61" y1="21" x2="115" y2="61" gradientUnits="userSpaceOnUse">
    <stop stop-color="#91c4ff"/><stop offset=".65" stop-color="#558afc"/><stop offset="1" stop-color="#305bf1"/>
   </linearGradient>
   <linearGradient id="wing" x1="83" y1="39" x2="124" y2="75" gradientUnits="userSpaceOnUse">
    <stop stop-color="#4580ff"/><stop offset="1" stop-color="#2144d9"/>
   </linearGradient>
   <linearGradient id="fold" x1="85" y1="68" x2="139" y2="18" gradientUnits="userSpaceOnUse">
    <stop stop-color="#224bc1"/><stop offset="1" stop-color="#629dff"/>
   </linearGradient>
   <radialGradient id="shadow"><stop stop-color="#607de5" stop-opacity=".26"/><stop offset="1" stop-color="#95b3fa" stop-opacity="0"/></radialGradient>
  </defs>
  <ellipse cx="100" cy="94" rx="53" ry="8" fill="url(#shadow)"/>
  <path d="M3 79c24 13 43 9 51-3 11-15-7-23-13-9-5 13 15 20 35 2" stroke="#86a9f6" stroke-width="1.7" stroke-linecap="round" stroke-dasharray="4 5"/>
  <path d="M55 43.5 142 13 83 56.5 55 46c-1.5-.6-1.5-2 0-2.5Z" fill="url(#paper)"/>
  <path d="m83 56.5 59-43.5-47 54-11 12Z" fill="url(#fold)"/>
  <path d="m84 79 9-18 12 7Z" fill="#173aa9"/>
  <path d="m93 61 49-48-20 66c-.6 2-2 2.5-3.7 1.3Z" fill="url(#wing)"/>
  <path d="M84 56 142 13 93 61l-9 18Z" fill="#b3d3ff"/>
  <path d="M48 22v11m-5-5h10m86 40v8m-4-4h8" stroke="#8cb0ff" stroke-width="2.3" stroke-linecap="round"/>
  <path d="m33 45-9 3m10 5-15 5" stroke="#b4cbff" stroke-width="3.3" stroke-linecap="round"/>
  <circle cx="82" cy="20" r="2.4" fill="#b0ccff"/><circle cx="152" cy="51" r="2.5" fill="#80a5f9"/>
 </svg>
</template>

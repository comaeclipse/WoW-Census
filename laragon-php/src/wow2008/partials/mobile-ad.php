<?php
namespace Wow2008;
/**
 * Phone-width ad strip between the menu and the page body. Above 900px it is
 * removed and the header and sidebar units run instead. On phones those hidden
 * units are removed first: push() fills the first unfilled <ins> on the page,
 * and a hidden one fails with "availableWidth=0".
 */
?>
<div class="mobile-ad">
  <div class="mobile-ad-label">Advertisement</div>
  <!-- top_mobile -->
  <ins class="adsbygoogle"
       style="display:block"
       data-ad-client="ca-pub-4396914692724371"
       data-ad-slot="6672541829"
       data-ad-format="auto"
       data-full-width-responsive="true"></ins>
  <script>
    (function () {
      var unit = document.currentScript.previousElementSibling;
      if (matchMedia('(max-width:900px)').matches) {
        document.querySelectorAll('.header-ad ins, .nav-ad ins').forEach(function (el) { el.remove(); });
        (adsbygoogle = window.adsbygoogle || []).push({});
      } else {
        unit.remove();
      }
    })();
  </script>
</div>

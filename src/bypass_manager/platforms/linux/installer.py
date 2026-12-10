"""Установка компонентов Linux (PLAN.md §7, фаза 5, подшаг 5B).

``ManifestComponentInstaller`` перенесён в ``platforms.common`` (5C):
механизм ОС-независим (``ComponentInstaller`` фаза 1 — sha256 до
публикации, staging, атомарный rename, бэкапы). Здесь re-export для
совместимости импортов из ``platforms.linux``.

Linux-специфика установки zapret2/sing-box — shell-часть omarchy
(``install.sh``, AUR-хелпер, root из терминала); адаптер манифеста её
не дублирует, шов ``install_command`` у ``Zapret2DpiBypass`` подключает
фактические команды при внедрении.
"""

from bypass_manager.platforms.common import ManifestComponentInstaller

__all__ = ["ManifestComponentInstaller"]

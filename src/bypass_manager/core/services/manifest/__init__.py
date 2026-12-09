"""Загрузчик компонентов: манифест, платформа, загрузка с sha256-сверкой.

Чистая логика (схема, detect_platform, asset_url, verify_sha256) — в
``core/domain/manifest.py``; здесь — I/O через порты (PLAN.md §5.5).
"""

from .errors import ManifestError
from .installer import ComponentInstaller
from .loader import load_manifest

__all__ = [
    "ComponentInstaller",
    "ManifestError",
    "load_manifest",
]

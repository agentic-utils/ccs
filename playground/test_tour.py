import unittest

from tour import practice_url


class TourTest(unittest.TestCase):
    def test_only_chosen_port(self):
        url = "http://127.0.0.1:38001/p/demo/"
        screen = "Web UI on, this Mac only, not opened: " + url
        self.assertEqual(practice_url(screen, 38001), url)
        with self.assertRaises(RuntimeError):
            practice_url(screen, 38002)
